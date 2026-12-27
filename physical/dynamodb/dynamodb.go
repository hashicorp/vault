// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package dynamodb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	pkgPath "path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"
	"github.com/cenkalti/backoff/v7"
	cleanhttp "github.com/hashicorp/go-cleanhttp"
	log "github.com/hashicorp/go-hclog"
	metrics "github.com/hashicorp/go-metrics/compat"
	awsutil "github.com/hashicorp/go-secure-stdlib/awsutil/v2"
	"github.com/hashicorp/go-secure-stdlib/permitpool"
	uuid "github.com/hashicorp/go-uuid"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/physical"
)

const (
	// DefaultDynamoDBRegion is used when no region is configured
	// explicitly.
	DefaultDynamoDBRegion = "us-east-1"
	// DefaultDynamoDBTableName is used when no table name
	// is configured explicitly.
	DefaultDynamoDBTableName = "vault-dynamodb-backend"

	// DefaultDynamoDBReadCapacity is the default read capacity
	// that is used when none is configured explicitly.
	DefaultDynamoDBReadCapacity = 5
	// DefaultDynamoDBWriteCapacity is the default write capacity
	// that is used when none is configured explicitly.
	DefaultDynamoDBWriteCapacity = 5

	// DefaultDynamoDBBillingMode is the default billing mode
	// that is used when none is configured explicitly.
	DefaultDynamoDBBillingMode = "PROVISIONED"

	// DynamoDBEmptyPath is the string that is used instead of
	// empty strings when stored in DynamoDB.
	DynamoDBEmptyPath = " "
	// DynamoDBLockPrefix is the prefix used to mark DynamoDB records
	// as locks. This prefix causes them not to be returned by
	// List operations.
	DynamoDBLockPrefix = "_"

	// The lock TTL matches the default that Consul API uses, 15 seconds.
	DynamoDBLockTTL = 15 * time.Second

	// The amount of time to wait between the lock renewals
	DynamoDBLockRenewInterval = 5 * time.Second

	// DynamoDBLockRetryInterval is the amount of time to wait
	// if a lock fails before trying again.
	DynamoDBLockRetryInterval = time.Second
	// DynamoDBWatchRetryMax is the number of times to re-try a
	// failed watch before signaling that leadership is lost.
	DynamoDBWatchRetryMax = 5
	// DynamoDBWatchRetryInterval is the amount of time to wait
	// if a watch fails before trying again.
	DynamoDBWatchRetryInterval = 5 * time.Second

	// DynamoDBTableCreationTimeout is the maximum time to wait for a newly
	// created DynamoDB table to become ACTIVE.
	DynamoDBTableCreationTimeout = 5 * time.Minute
)

// Verify DynamoDBBackend satisfies the correct interfaces
var (
	_ physical.Backend   = (*DynamoDBBackend)(nil)
	_ physical.HABackend = (*DynamoDBBackend)(nil)
	_ physical.Lock      = (*DynamoDBLock)(nil)
)

// DynamoDBBackend is a physical backend that stores data in
// a DynamoDB table. It can be run in high-availability mode
// as DynamoDB has locking capabilities.
type DynamoDBBackend struct {
	table      string
	client     *dynamodb.Client
	logger     log.Logger
	haEnabled  bool
	permitPool *PermitPoolWithMetrics
}

// DynamoDBRecord is the representation of a vault entry in
// DynamoDB. The vault key is split up into two components
// (Path and Key) in order to allow more efficient listings.
type DynamoDBRecord struct {
	Path  string
	Key   string
	Value []byte
}

// DynamoDBLock implements a lock using an DynamoDB client.
type DynamoDBLock struct {
	backend    *DynamoDBBackend
	value, key string
	identity   string
	held       bool
	lock       sync.Mutex
	// Allow modifying the Lock durations for ease of unit testing.
	renewInterval      time.Duration
	ttl                time.Duration
	watchRetryInterval time.Duration
}

type DynamoDBLockRecord struct {
	Path     string
	Key      string
	Value    []byte
	Identity []byte
	Expires  int64
}

type PermitPoolWithMetrics struct {
	permitpool.Pool
	pendingPermits int32
	poolSize       int
}

// NewDynamoDBBackend constructs a DynamoDB backend. If the
// configured DynamoDB table does not exist, it creates it.
func NewDynamoDBBackend(conf map[string]string, logger log.Logger) (physical.Backend, error) {
	table := os.Getenv("AWS_DYNAMODB_TABLE")
	if table == "" {
		table = conf["table"]
		if table == "" {
			table = DefaultDynamoDBTableName
		}
	}
	readCapacityString := os.Getenv("AWS_DYNAMODB_READ_CAPACITY")
	if readCapacityString == "" {
		readCapacityString = conf["read_capacity"]
		if readCapacityString == "" {
			readCapacityString = "0"
		}
	}
	readCapacity, err := strconv.Atoi(readCapacityString)
	if err != nil {
		return nil, fmt.Errorf("invalid read capacity: %q", readCapacityString)
	}
	if readCapacity == 0 {
		readCapacity = DefaultDynamoDBReadCapacity
	}

	writeCapacityString := os.Getenv("AWS_DYNAMODB_WRITE_CAPACITY")
	if writeCapacityString == "" {
		writeCapacityString = conf["write_capacity"]
		if writeCapacityString == "" {
			writeCapacityString = "0"
		}
	}
	writeCapacity, err := strconv.Atoi(writeCapacityString)
	if err != nil {
		return nil, fmt.Errorf("invalid write capacity: %q", writeCapacityString)
	}
	if writeCapacity == 0 {
		writeCapacity = DefaultDynamoDBWriteCapacity
	}

	billingMode := os.Getenv("AWS_DYNAMODB_BILLING_MODE")
	if billingMode == "" {
		billingMode = conf["billing_mode"]
		if billingMode == "" {
			billingMode = DefaultDynamoDBBillingMode
		}
	}
	if billingMode != "PROVISIONED" && billingMode != "PAY_PER_REQUEST" {
		return nil, fmt.Errorf("invalid billing mode: %q", billingMode)
	}

	endpoint := os.Getenv("AWS_DYNAMODB_ENDPOINT")
	if endpoint == "" {
		endpoint = conf["endpoint"]
	}
	region := os.Getenv("AWS_DYNAMODB_REGION")
	if region == "" {
		region = os.Getenv("AWS_REGION")
		if region == "" {
			region = os.Getenv("AWS_DEFAULT_REGION")
			if region == "" {
				region = conf["region"]
				if region == "" {
					region = DefaultDynamoDBRegion
				}
			}
		}
	}

	dynamodbMaxRetryString := os.Getenv("AWS_DYNAMODB_MAX_RETRIES")
	if dynamodbMaxRetryString == "" {
		dynamodbMaxRetryString = conf["dynamodb_max_retries"]
	}
	// A nil max retries pointer instructs the SDK to use its default retry
	// behavior, matching the prior aws.UseServiceDefaultRetries semantics.
	var dynamodbMaxRetry *int
	if dynamodbMaxRetryString != "" {
		maxRetry, err := strconv.Atoi(dynamodbMaxRetryString)
		if err != nil {
			return nil, fmt.Errorf("invalid max retry: %q", dynamodbMaxRetryString)
		}
		dynamodbMaxRetry = &maxRetry
	}

	dynamodbAllowUpdates := os.Getenv("AWS_DYNAMODB_ALLOW_UPDATES")
	if dynamodbAllowUpdates == "" {
		dynamodbAllowUpdates = conf["dynamodb_allow_updates"]
	}
	allowUpdates := dynamodbAllowUpdates != ""

	pooledTransport := cleanhttp.DefaultPooledTransport()
	pooledTransport.MaxIdleConnsPerHost = consts.ExpirationRestoreWorkerCount

	credsConfig := &awsutil.CredentialsConfig{
		AccessKey:    conf["access_key"],
		SecretKey:    conf["secret_key"],
		SessionToken: conf["session_token"],
		Region:       region,
		MaxRetries:   dynamodbMaxRetry,
		HTTPClient: &http.Client{
			Transport: pooledTransport,
		},
		Logger: logger,
	}

	ctx := context.Background()

	// awsutil evaluates the shared-credentials option from the arguments passed
	// to GenerateCredentialChain (not the CredentialsConfig struct), and it
	// defaults to true. When no static credentials are configured, forcing the
	// shared "default" profile makes SDK v2 credential resolution short-circuit
	// to that profile (with an empty credentials-file path) and skip the
	// environment and IMDS/ECS providers. Disabling it here lets the default
	// chain (env vars, shared config, IMDS/ECS) resolve naturally, matching the
	// v1 SDK behavior.
	var chainOptions []awsutil.Option
	if credsConfig.AccessKey == "" && credsConfig.SecretKey == "" {
		chainOptions = append(chainOptions, awsutil.WithSharedCredentials(false))
	}
	awsConf, err := credsConfig.GenerateCredentialChain(ctx, chainOptions...)
	if err != nil {
		return nil, fmt.Errorf("Could not establish AWS configuration: %w", err)
	}

	client := dynamodb.NewFromConfig(*awsConf, func(o *dynamodb.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})

	if err := ensureTableExists(ctx, client, table, readCapacity, writeCapacity, billingMode, allowUpdates); err != nil {
		return nil, err
	}

	haEnabled := os.Getenv("DYNAMODB_HA_ENABLED")
	if haEnabled == "" {
		haEnabled = conf["ha_enabled"]
	}
	haEnabledBool, _ := strconv.ParseBool(haEnabled)

	maxParStr, ok := conf["max_parallel"]
	var maxParInt int
	if ok {
		maxParInt, err = strconv.Atoi(maxParStr)
		if err != nil {
			return nil, fmt.Errorf("failed parsing max_parallel parameter: %w", err)
		}
		if logger.IsDebug() {
			logger.Debug("max_parallel set", "max_parallel", maxParInt)
		}
	}

	return &DynamoDBBackend{
		table:      table,
		client:     client,
		permitPool: NewPermitPoolWithMetrics(maxParInt),
		haEnabled:  haEnabledBool,
		logger:     logger,
	}, nil
}

// Put is used to insert or update an entry
func (d *DynamoDBBackend) Put(ctx context.Context, entry *physical.Entry) error {
	defer metrics.MeasureSince([]string{"dynamodb", "put"}, time.Now())

	record := DynamoDBRecord{
		Path:  recordPathForVaultKey(entry.Key),
		Key:   recordKeyForVaultKey(entry.Key),
		Value: entry.Value,
	}
	item, err := attributevalue.MarshalMap(record)
	if err != nil {
		return fmt.Errorf("could not convert prefix record to DynamoDB item: %w", err)
	}
	requests := []types.WriteRequest{{
		PutRequest: &types.PutRequest{
			Item: item,
		},
	}}

	for _, prefix := range physical.Prefixes(entry.Key) {
		record = DynamoDBRecord{
			Path: recordPathForVaultKey(prefix),
			Key:  fmt.Sprintf("%s/", recordKeyForVaultKey(prefix)),
		}
		item, err := attributevalue.MarshalMap(record)
		if err != nil {
			return fmt.Errorf("could not convert prefix record to DynamoDB item: %w", err)
		}
		requests = append(requests, types.WriteRequest{
			PutRequest: &types.PutRequest{
				Item: item,
			},
		})
	}

	return d.batchWriteRequests(ctx, requests)
}

// Get is used to fetch an entry
func (d *DynamoDBBackend) Get(ctx context.Context, key string) (*physical.Entry, error) {
	defer metrics.MeasureSince([]string{"dynamodb", "get"}, time.Now())

	if err := d.permitPool.Acquire(ctx); err != nil {
		return nil, err
	}
	defer d.permitPool.Release()

	resp, err := d.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(d.table),
		ConsistentRead: aws.Bool(true),
		Key: map[string]types.AttributeValue{
			"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(key)},
			"Key":  &types.AttributeValueMemberS{Value: recordKeyForVaultKey(key)},
		},
	})
	if err != nil {
		return nil, err
	}
	if resp.Item == nil {
		return nil, nil
	}

	record := &DynamoDBRecord{}
	if err := attributevalue.UnmarshalMap(resp.Item, record); err != nil {
		return nil, err
	}

	return &physical.Entry{
		Key:   vaultKey(record),
		Value: record.Value,
	}, nil
}

// Delete is used to permanently delete an entry
func (d *DynamoDBBackend) Delete(ctx context.Context, key string) error {
	defer metrics.MeasureSince([]string{"dynamodb", "delete"}, time.Now())

	requests := []types.WriteRequest{{
		DeleteRequest: &types.DeleteRequest{
			Key: map[string]types.AttributeValue{
				"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(key)},
				"Key":  &types.AttributeValueMemberS{Value: recordKeyForVaultKey(key)},
			},
		},
	}}

	// Clean up empty "folders" by looping through all levels of the path to the item being deleted looking for
	// children. Loop from deepest path to shallowest, and only consider items children if they are not going to be
	// deleted by our batch delete request. If a path has no valid children, then it should be considered an empty
	// "folder" and be deleted along with the original item in our batch job. Because we loop from deepest path to
	// shallowest, once we find a path level that contains valid children we can stop the cleanup operation.
	prefixes := physical.Prefixes(key)
	sort.Sort(sort.Reverse(sort.StringSlice(prefixes)))
	for index, prefix := range prefixes {
		// Because delete batches its requests, we need to pass keys we know are going to be deleted into
		// hasChildren so it can exclude those when it determines if there WILL be any children left after
		// the delete operations have completed.
		var excluded []string
		if index == 0 {
			// This is the value we know for sure is being deleted
			excluded = append(excluded, recordKeyForVaultKey(key))
		} else {
			// The previous path doesn't count as a child, since if we're still looping, we've found no children
			excluded = append(excluded, recordKeyForVaultKey(prefixes[index-1]))
		}

		hasChildren, err := d.hasChildren(ctx, prefix, excluded)
		if err != nil {
			return err
		}

		if !hasChildren {
			// If there are no children other than ones we know are being deleted then cleanup empty "folder" pointers
			requests = append(requests, types.WriteRequest{
				DeleteRequest: &types.DeleteRequest{
					Key: map[string]types.AttributeValue{
						"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(prefix)},
						"Key":  &types.AttributeValueMemberS{Value: fmt.Sprintf("%s/", recordKeyForVaultKey(prefix))},
					},
				},
			})
		} else {
			// This loop starts at the deepest path and works backwards looking for children
			// once a deeper level of the path has been found to have children there is no
			// more cleanup that needs to happen, otherwise we might remove folder pointers
			// to that deeper path making it "undiscoverable" with the list operation
			break
		}
	}

	return d.batchWriteRequests(ctx, requests)
}

// List is used to list all the keys under a given
// prefix, up to the next prefix.
func (d *DynamoDBBackend) List(ctx context.Context, prefix string) ([]string, error) {
	defer metrics.MeasureSince([]string{"dynamodb", "list"}, time.Now())

	prefix = strings.TrimSuffix(prefix, "/")

	keys := []string{}
	prefix = escapeEmptyPath(prefix)
	queryInput := &dynamodb.QueryInput{
		TableName:      aws.String(d.table),
		ConsistentRead: aws.Bool(true),
		KeyConditions: map[string]types.Condition{
			"Path": {
				ComparisonOperator: types.ComparisonOperatorEq,
				AttributeValueList: []types.AttributeValue{
					&types.AttributeValueMemberS{Value: prefix},
				},
			},
		},
		ProjectionExpression: aws.String("#key, #path"),
		ExpressionAttributeNames: map[string]string{
			"#key":  "Key",
			"#path": "Path",
		},
	}

	if err := d.permitPool.Acquire(ctx); err != nil {
		return nil, err
	}
	defer d.permitPool.Release()

	paginator := dynamodb.NewQueryPaginator(d.client, queryInput)
	for paginator.HasMorePages() {
		out, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		var record DynamoDBRecord
		for _, item := range out.Items {
			if err := attributevalue.UnmarshalMap(item, &record); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(record.Key, DynamoDBLockPrefix) {
				keys = append(keys, record.Key)
			}
		}
	}

	return keys, nil
}

// hasChildren returns true if there exist items below a certain path prefix.
// To do so, the method fetches such items from DynamoDB. This method is primarily
// used by Delete. Because DynamoDB requests are batched this method is being called
// before any deletes take place. To account for that hasChildren accepts a slice of
// strings representing values we expect to find that should NOT be counted as children
// because they are going to be deleted.
func (d *DynamoDBBackend) hasChildren(ctx context.Context, prefix string, exclude []string) (bool, error) {
	prefix = strings.TrimSuffix(prefix, "/")
	prefix = escapeEmptyPath(prefix)

	queryInput := &dynamodb.QueryInput{
		TableName:      aws.String(d.table),
		ConsistentRead: aws.Bool(true),
		KeyConditions: map[string]types.Condition{
			"Path": {
				ComparisonOperator: types.ComparisonOperatorEq,
				AttributeValueList: []types.AttributeValue{
					&types.AttributeValueMemberS{Value: prefix},
				},
			},
		},
		ProjectionExpression: aws.String("#key, #path"),
		ExpressionAttributeNames: map[string]string{
			"#key":  "Key",
			"#path": "Path",
		},
		// Avoid fetching too many items from DynamoDB for performance reasons.
		// We want to know if there are any children we don't expect to see.
		// Answering that question requires fetching a minimum of one more item
		// than the number we expect. In most cases this value will be 2
		Limit: aws.Int32(int32(len(exclude) + 1)),
	}

	if err := d.permitPool.Acquire(ctx); err != nil {
		return false, err
	}
	defer d.permitPool.Release()

	out, err := d.client.Query(ctx, queryInput)
	if err != nil {
		return false, err
	}
	var childrenExist bool
	for _, item := range out.Items {
		key := item["Key"].(*types.AttributeValueMemberS).Value
		// An item is a child we didn't expect only if it matches NONE of the
		// excluded keys. Look for "folder" pointer keys (trailing slash) and
		// regular value keys (no trailing slash).
		isExcluded := false
		for _, excluded := range exclude {
			if key == excluded || key == fmt.Sprintf("%s/", excluded) {
				isExcluded = true
				break
			}
		}
		if !isExcluded {
			// We only need to find ONE child we didn't expect to.
			childrenExist = true
			break
		}
	}

	return childrenExist, nil
}

// LockWith is used for mutual exclusion based on the given key.
func (d *DynamoDBBackend) LockWith(key, value string) (physical.Lock, error) {
	identity, err := uuid.GenerateUUID()
	if err != nil {
		return nil, err
	}
	return &DynamoDBLock{
		backend:            d,
		key:                pkgPath.Join(pkgPath.Dir(key), DynamoDBLockPrefix+pkgPath.Base(key)),
		value:              value,
		identity:           identity,
		renewInterval:      DynamoDBLockRenewInterval,
		ttl:                DynamoDBLockTTL,
		watchRetryInterval: DynamoDBWatchRetryInterval,
	}, nil
}

func (d *DynamoDBBackend) HAEnabled() bool {
	return d.haEnabled
}

// batchWriteRequests takes a list of write requests and executes them in batches
// with a maximum size of 25 (which is the limit of BatchWriteItem requests).
func (d *DynamoDBBackend) batchWriteRequests(ctx context.Context, requests []types.WriteRequest) error {
	for len(requests) > 0 {
		batchSize := min(len(requests), 25)
		batch := map[string][]types.WriteRequest{d.table: requests[:batchSize]}
		requests = requests[batchSize:]

		var err error
		if err := d.permitPool.Acquire(ctx); err != nil {
			return err
		}

		boff := backoff.NewExponentialBackOff()
		boffDeadline := time.Now().Add(600 * time.Second)

		for len(batch) > 0 {
			var output *dynamodb.BatchWriteItemOutput
			output, err = d.client.BatchWriteItem(ctx, &dynamodb.BatchWriteItemInput{
				RequestItems: batch,
			})
			if err != nil {
				break
			}

			if len(output.UnprocessedItems) == 0 {
				break
			} else {
				duration := boff.NextBackOff()
				if !time.Now().Add(duration).After(boffDeadline) {
					batch = output.UnprocessedItems
					time.Sleep(duration)
				} else {
					err = errors.New("dynamodb: timeout handling UnproccessedItems")
					break
				}
			}
		}

		d.permitPool.Release()
		if err != nil {
			return err
		}
	}
	return nil
}

// Lock tries to acquire the lock by repeatedly trying to create
// a record in the DynamoDB table. It will block until either the
// stop channel is closed or the lock could be acquired successfully.
// The returned channel will be closed once the lock is deleted or
// changed in the DynamoDB table.
func (l *DynamoDBLock) Lock(stopCh <-chan struct{}) (doneCh <-chan struct{}, retErr error) {
	l.lock.Lock()
	defer l.lock.Unlock()
	if l.held {
		return nil, fmt.Errorf("lock already held")
	}

	done := make(chan struct{})
	// close done channel even in case of error
	defer func() {
		if retErr != nil {
			close(done)
		}
	}()

	var (
		stop    = make(chan struct{})
		success = make(chan struct{})
		errors  = make(chan error)
		leader  = make(chan struct{})
	)
	// try to acquire the lock asynchronously
	go l.tryToLock(stop, success, errors)

	select {
	case <-success:
		l.held = true
		// after acquiring it successfully, we must renew the lock periodically,
		// and watch the lock in order to close the leader channel
		// once it is lost.
		go l.periodicallyRenewLock(leader)
		go l.watch(leader)
	case retErr = <-errors:
		close(stop)
		return nil, retErr
	case <-stopCh:
		close(stop)
		return nil, nil
	}

	return leader, retErr
}

// Unlock releases the lock by deleting the lock record from the
// DynamoDB table.
func (l *DynamoDBLock) Unlock() error {
	l.lock.Lock()
	defer l.lock.Unlock()
	if !l.held {
		return nil
	}

	l.held = false

	// Conditionally delete after check that the key is actually this Vault's and
	// not been already claimed by another leader
	condition := "#identity = :identity"
	deleteMyLock := &dynamodb.DeleteItemInput{
		TableName:           &l.backend.table,
		ConditionExpression: &condition,
		Key: map[string]types.AttributeValue{
			"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(l.key)},
			"Key":  &types.AttributeValueMemberS{Value: recordKeyForVaultKey(l.key)},
		},
		ExpressionAttributeNames: map[string]string{
			"#identity": "Identity",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":identity": &types.AttributeValueMemberB{Value: []byte(l.identity)},
		},
	}

	_, err := l.backend.client.DeleteItem(context.Background(), deleteMyLock)
	if isConditionCheckFailed(err) {
		err = nil
	}

	return err
}

// Value checks whether or not the lock is held by any instance of DynamoDBLock,
// including this one, and returns the current value.
func (l *DynamoDBLock) Value() (bool, string, error) {
	entry, err := l.backend.Get(context.Background(), l.key)
	if err != nil {
		return false, "", err
	}
	if entry == nil {
		return false, "", nil
	}

	return true, string(entry.Value), nil
}

// tryToLock tries to create a new item in DynamoDB
// every `DynamoDBLockRetryInterval`. As long as the item
// cannot be created (because it already exists), it will
// be retried. If the operation fails due to an error, it
// is sent to the errors channel.
// When the lock could be acquired successfully, the success
// channel is closed.
func (l *DynamoDBLock) tryToLock(stop, success chan struct{}, errors chan error) {
	ticker := time.NewTicker(DynamoDBLockRetryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			err := l.updateItem(true)
			if err != nil {
				if isAWSError(err) {
					// Don't report a condition check failure, this means that the lock
					// is already being held.
					if !isConditionCheckFailed(err) {
						errors <- err
					}
				} else {
					// Its not an AWS error, and is probably not transient, bail out.
					errors <- err
					return
				}
			} else {
				close(success)
				return
			}
		}
	}
}

func (l *DynamoDBLock) periodicallyRenewLock(done chan struct{}) {
	ticker := time.NewTicker(l.renewInterval)
	for {
		select {
		case <-ticker.C:
			// This should not renew the lock if the lock was deleted from under you.
			err := l.updateItem(false)
			if err != nil {
				if !isConditionCheckFailed(err) {
					l.backend.logger.Error("error renewing leadership lock", "error", err)
				}
			}
		case <-done:
			ticker.Stop()
			return
		}
	}
}

// Attempts to put/update the dynamodb item using condition expressions to
// evaluate the TTL.
func (l *DynamoDBLock) updateItem(createIfMissing bool) error {
	now := time.Now()

	conditionExpression := ""
	if createIfMissing {
		conditionExpression += "attribute_not_exists(#path) or " +
			"attribute_not_exists(#key) or "
	} else {
		conditionExpression += "attribute_exists(#path) and " +
			"attribute_exists(#key) and "
	}

	// To work when upgrading from older versions that did not include the
	// Identity attribute, we first check if the attr doesn't exist, and if
	// it does, then we check if the identity is equal to our own.
	// We also write if the lock expired.
	conditionExpression += "(attribute_not_exists(#identity) or #identity = :identity or #expires <= :now)"

	_, err := l.backend.client.UpdateItem(context.Background(), &dynamodb.UpdateItemInput{
		TableName: aws.String(l.backend.table),
		Key: map[string]types.AttributeValue{
			"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(l.key)},
			"Key":  &types.AttributeValueMemberS{Value: recordKeyForVaultKey(l.key)},
		},
		UpdateExpression: aws.String("SET #value=:value, #identity=:identity, #expires=:expires"),
		// If both key and path already exist, we can only write if
		// A. identity is equal to our identity (or the identity doesn't exist)
		// or
		// B. The ttl on the item is <= to the current time
		ConditionExpression: aws.String(conditionExpression),
		ExpressionAttributeNames: map[string]string{
			"#path":     "Path",
			"#key":      "Key",
			"#identity": "Identity",
			"#expires":  "Expires",
			"#value":    "Value",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":identity": &types.AttributeValueMemberB{Value: []byte(l.identity)},
			":value":    &types.AttributeValueMemberB{Value: []byte(l.value)},
			":now":      &types.AttributeValueMemberN{Value: strconv.FormatInt(now.UnixNano(), 10)},
			":expires":  &types.AttributeValueMemberN{Value: strconv.FormatInt(now.Add(l.ttl).UnixNano(), 10)},
		},
	})

	return err
}

// watch checks whether the lock has changed in the
// DynamoDB table and closes the leader channel if so.
// The interval is set by `DynamoDBWatchRetryInterval`.
// If an error occurs during the check, watch will retry
// the operation for `DynamoDBWatchRetryMax` times and
// close the leader channel if it can't succeed.
func (l *DynamoDBLock) watch(lost chan struct{}) {
	retries := DynamoDBWatchRetryMax

	ticker := time.NewTicker(l.watchRetryInterval)
WatchLoop:
	for {
		select {
		case <-ticker.C:
			resp, err := l.backend.client.GetItem(context.Background(), &dynamodb.GetItemInput{
				TableName:      aws.String(l.backend.table),
				ConsistentRead: aws.Bool(true),
				Key: map[string]types.AttributeValue{
					"Path": &types.AttributeValueMemberS{Value: recordPathForVaultKey(l.key)},
					"Key":  &types.AttributeValueMemberS{Value: recordKeyForVaultKey(l.key)},
				},
			})
			if err != nil {
				retries--
				if retries == 0 {
					break WatchLoop
				}
				continue
			}

			if resp == nil {
				break WatchLoop
			}
			record := &DynamoDBLockRecord{}
			err = attributevalue.UnmarshalMap(resp.Item, record)
			if err != nil || string(record.Identity) != l.identity {
				break WatchLoop
			}
		}
		retries = DynamoDBWatchRetryMax
	}

	close(lost)
}

// ensureTableExists creates a DynamoDB table with a given
// DynamoDB client.
// If the table already exists, it is not being reconfigured unless allowUpdates is true.
func ensureTableExists(ctx context.Context, client *dynamodb.Client, table string, readCapacity, writeCapacity int, billingMode string, allowUpdates bool) error {
	tableDescription, err := client.DescribeTable(ctx, &dynamodb.DescribeTableInput{
		TableName: aws.String(table),
	})
	if err != nil {
		var notFoundErr *types.ResourceNotFoundException
		if errors.As(err, &notFoundErr) {
			createTableRequest := &dynamodb.CreateTableInput{
				TableName: aws.String(table),
				KeySchema: []types.KeySchemaElement{{
					AttributeName: aws.String("Path"),
					KeyType:       types.KeyTypeHash,
				}, {
					AttributeName: aws.String("Key"),
					KeyType:       types.KeyTypeRange,
				}},
				AttributeDefinitions: []types.AttributeDefinition{{
					AttributeName: aws.String("Path"),
					AttributeType: types.ScalarAttributeTypeS,
				}, {
					AttributeName: aws.String("Key"),
					AttributeType: types.ScalarAttributeTypeS,
				}},
			}
			createTableRequest.BillingMode = types.BillingMode(billingMode)
			if billingMode != "PAY_PER_REQUEST" {
				// Non-PAY_PER_REQUEST billing modes require setting provisioned capacity units.
				createTableRequest.ProvisionedThroughput = &types.ProvisionedThroughput{
					ReadCapacityUnits:  aws.Int64(int64(readCapacity)),
					WriteCapacityUnits: aws.Int64(int64(writeCapacity)),
				}
			}
			_, err := client.CreateTable(ctx, createTableRequest)
			if err != nil {
				return err
			}

			err = dynamodb.NewTableExistsWaiter(client).Wait(ctx, &dynamodb.DescribeTableInput{
				TableName: aws.String(table),
			}, DynamoDBTableCreationTimeout)
			if err != nil {
				return err
			}
			// table created successfully
			return nil
		}
		return err
	}
	if allowUpdates && shouldUpdateTable(tableDescription.Table, billingMode, readCapacity, writeCapacity) {
		// this will only change the BillingMode or the read/write capacity
		updateTableRequest := &dynamodb.UpdateTableInput{
			TableName: aws.String(table),
		}
		updateTableRequest.BillingMode = types.BillingMode(billingMode)
		if billingMode != "PAY_PER_REQUEST" {
			// Non-PAY_PER_REQUEST billing modes require setting provisioned capacity units.
			updateTableRequest.ProvisionedThroughput = &types.ProvisionedThroughput{
				ReadCapacityUnits:  aws.Int64(int64(readCapacity)),
				WriteCapacityUnits: aws.Int64(int64(writeCapacity)),
			}
		}
		_, err := client.UpdateTable(ctx, updateTableRequest)
		if err != nil {
			return err
		}
	}

	return nil
}

// shouldUpdateTable compares the billingMode and provisioned capacity of the existing table with the
// desired billingMode and capacity
func shouldUpdateTable(tableDescription *types.TableDescription, billingMode string, readCapacity, writeCapacity int) bool {
	existingBillingMode := "PROVISIONED"
	// the dynamodb service returns nil when PROVISIONED is the billingMode
	// as it is the default
	billingSummary := tableDescription.BillingModeSummary
	if billingSummary != nil {
		existingBillingMode = string(billingSummary.BillingMode)
	}
	if existingBillingMode != billingMode {
		return true
	}
	// PAY_PER_REQUEST tables have no provisioned capacity to compare, and
	// DynamoDB may return a nil ProvisionedThroughput for them.
	if billingMode == "PAY_PER_REQUEST" {
		return false
	}
	provisionedThroughput := tableDescription.ProvisionedThroughput
	if provisionedThroughput == nil || provisionedThroughput.ReadCapacityUnits == nil || provisionedThroughput.WriteCapacityUnits == nil {
		return false
	}
	if int64(readCapacity) != *(provisionedThroughput.ReadCapacityUnits) || int64(writeCapacity) != *(provisionedThroughput.WriteCapacityUnits) {
		return true
	}
	return false
}

// recordPathForVaultKey transforms a vault key into
// a value suitable for the `DynamoDBRecord`'s `Path`
// property. This path equals the vault key without
// its last component.
func recordPathForVaultKey(key string) string {
	if strings.Contains(key, "/") {
		return pkgPath.Dir(key)
	}
	return DynamoDBEmptyPath
}

// recordKeyForVaultKey transforms a vault key into
// a value suitable for the `DynamoDBRecord`'s `Key`
// property. This path equals the vault key's
// last component.
func recordKeyForVaultKey(key string) string {
	return pkgPath.Base(key)
}

// vaultKey returns the vault key for a given record
// from the DynamoDB table. This is the combination of
// the records Path and Key.
func vaultKey(record *DynamoDBRecord) string {
	path := unescapeEmptyPath(record.Path)
	if path == "" {
		return record.Key
	}
	return pkgPath.Join(record.Path, record.Key)
}

// escapeEmptyPath is used to escape the root key's path
// with a value that can be stored in DynamoDB. DynamoDB
// does not allow values to be empty strings.
func escapeEmptyPath(s string) string {
	if s == "" {
		return DynamoDBEmptyPath
	}
	return s
}

// unescapeEmptyPath is the opposite of `escapeEmptyPath`.
func unescapeEmptyPath(s string) string {
	if s == DynamoDBEmptyPath {
		return ""
	}
	return s
}

// isAWSError returns true if the given error is an error returned by the AWS
// API (i.e. it implements the smithy.APIError interface).
func isAWSError(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr)
}

// isConditionCheckFailed tests whether err is a ConditionalCheckFailedException
// from the AWS SDK.
func isConditionCheckFailed(err error) bool {
	if err != nil {
		var ccf *types.ConditionalCheckFailedException
		return errors.As(err, &ccf)
	}

	return false
}

// NewPermitPoolWithMetrics returns a new permit pool with the provided
// number of permits which emits metrics
func NewPermitPoolWithMetrics(permits int) *PermitPoolWithMetrics {
	return &PermitPoolWithMetrics{
		Pool:           *permitpool.New(permits),
		pendingPermits: 0,
		poolSize:       permits,
	}
}

// Acquire returns when a permit has been acquired
func (c *PermitPoolWithMetrics) Acquire(ctx context.Context) error {
	atomic.AddInt32(&c.pendingPermits, 1)
	c.emitPermitMetrics()
	err := c.Pool.Acquire(ctx)
	atomic.AddInt32(&c.pendingPermits, -1)
	c.emitPermitMetrics()
	return err
}

// Release returns a permit to the pool
func (c *PermitPoolWithMetrics) Release() {
	c.Pool.Release()
	c.emitPermitMetrics()
}

// Get the number of requests in the permit pool
func (c *PermitPoolWithMetrics) CurrentPermits() int {
	return c.Pool.CurrentPermits()
}

func (c *PermitPoolWithMetrics) emitPermitMetrics() {
	metrics.SetGauge([]string{"dynamodb", "permit_pool", "pending_permits"}, float32(c.pendingPermits))
	metrics.SetGauge([]string{"dynamodb", "permit_pool", "active_permits"}, float32(c.Pool.CurrentPermits()))
	metrics.SetGauge([]string{"dynamodb", "permit_pool", "pool_size"}, float32(c.poolSize))
}
