// Copyright IBM Corp. 2016, 2025
// SPDX-License-Identifier: BUSL-1.1

package vault

import (
	"context"
	"regexp"
	"sync"

	log "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-memdb"
	"github.com/hashicorp/vault/helper/activationflags"
	"github.com/hashicorp/vault/helper/identity"
	"github.com/hashicorp/vault/helper/storagepacker"
	"github.com/hashicorp/vault/internalshared/metricsutil"
	"github.com/hashicorp/vault/internalshared/namespace"
	"github.com/hashicorp/vault/sdk/framework"
	"github.com/hashicorp/vault/sdk/helper/consts"
	"github.com/hashicorp/vault/sdk/helper/locksutil"
	"github.com/hashicorp/vault/sdk/logical"
)

const (
	// Storage prefixes
	entityPrefix = "entity/"
)

// metaKeyFormatRegEx checks if a metadata key string is valid
var metaKeyFormatRegEx = regexp.MustCompile(`^[a-zA-Z0-9=/+_-]+$`).MatchString

const (
	// The meta key prefix reserved for Vault's internal use
	metaKeyReservedPrefix = "vault-"

	// The maximum number of metadata key pairs allowed to be registered
	metaMaxKeyPairs = 64

	// The maximum allowed length of a metadata key
	metaKeyMaxLength = 128

	// The maximum allowed length of a metadata value
	metaValueMaxLength = 512
)

// IdentityStore is composed of its own storage view and a MemDB which
// maintains active in-memory replicas of the storage contents indexed by
// multiple fields.
type IdentityStore struct {
	// IdentityStore is a secret backend in Vault
	*framework.Backend

	// view is the storage sub-view where all the artifacts of identity store
	// gets persisted
	view logical.Storage

	// db is the in-memory database where the storage artifacts gets replicated
	// to enable richer queries based on multiple indexes.
	db *memdb.MemDB

	// entityMetadataDB is the in-memory database where frequently changing entity updates
	// like entity last login, or token creation timestamps are stored. These dbs are
	// separated to prevent frequent changes from affecting the main memdb instance.
	entityMetadataDB *memdb.MemDB
	// disableEntityMetadataTracking is set by environment variable and will prevent vault
	// from tracking entity metadata
	disableEntityMetadataTracking bool

	// entityMetadataLoadComplete closes only after all entity metadata objects have been
	// merged into memdb. This indicates vault is ready to 1) handle archive requests 2) flush timestamps
	entityMetadataLoadComplete chan struct{}
	entityMetadataLoadLock     sync.Mutex
	entityMetadataLoadCancel   context.CancelFunc

	// lock is the high-level IdentityStore lock, which protects underlying
	// state against concurrent modification/access. If needed, callers should
	// be sure to take this lock **before** (and never after) taking out any of
	// the lower-level locks to prevent deadlocks.
	lock sync.RWMutex

	// oidcLock is used to protect against concurrent changes to OIDC identity
	// objects.
	oidcLock sync.RWMutex

	generateJWKSLock sync.Mutex

	// groupLock is used to protect against concurrent changes to the group
	// table and storagepacker.
	groupLock sync.RWMutex

	// oidcCache stores common response data as well as when the periodic func needs
	// to run. This is conservatively managed, and most writes to the OIDC endpoints
	// will invalidate the cache.
	oidcCache *oidcCache

	// oidcAuthCodeCache stores OIDC authorization codes to be exchanged
	// for an ID token during an authorization code flow.
	oidcAuthCodeCache *oidcCache

	// logger is the server logger copied over from core
	logger log.Logger

	// entityPacker is used to pack multiple entity storage entries into 256
	// buckets
	entityPacker *storagepacker.StoragePacker

	// localAliasPacker is used to pack multiple local alias entries into lesser
	// storage entries. This is also used to cache entities in the secondary
	// clusters, those entities which were created by the primary but hasn't
	// reached secondary via invalidations.
	localAliasPacker *storagepacker.StoragePacker

	// groupPacker is used to pack multiple group storage entries into 256
	// buckets
	groupPacker *storagepacker.StoragePacker

	// tpmPacker is used to pack multiple TPM storage entries into 256
	// buckets
	tpmPacker *storagepacker.StoragePacker

	// tpmgroupPacker is used to pack multiple TPMGroup storage entries into 256
	// buckets
	tpmgroupPacker *storagepacker.StoragePacker

	// entityMetadataPacker is used to pack entity metadata entries into 256 buckets
	entityMetadataPacker *storagepacker.StoragePacker

	// disableLowerCaseNames: if true, Vault will NOT automatically resolve all entity names to lowercase,
	// meaning the Vault Identity Store is operating in case sensitive mode.
	disableLowerCasedNames bool

	router                          *Router
	redirectAddr                    string
	localNode                       LocalNode
	namespacer                      Namespacer
	metrics                         metricsutil.Metrics
	totpPersister                   TOTPPersister
	groupUpdater                    GroupUpdater
	tokenStorer                     TokenStorer
	entityCreator                   EntityCreator
	mountLister                     MountLister
	syntheticAliasAccessorValidator SyntheticAliasAccessorValidator
	mfaBackend                      *LoginMFABackend
	billingCounter                  BillingCounter
	cohortChecker                   AgentRegistryCohortChecker

	// aliasLocks is used to protect modifications to alias entries based on the uniqueness factor
	// which is name + accessor
	aliasLocks []*locksutil.LockEntry

	conflictResolver ConflictResolver

	// activationManager holds the Core reference to feature activation flags, so
	// we can set and query enablement of the scim and deduplication feature.
	activationManager      activationflags.ActivationManager
	activationErrorHandler Sealer

	// activateDeduplicationDone is a channel used for synchronization in testing
	activateDeduplicationDone chan struct{}

	// scimCleanupCtx is the context shared by all SCIM client cleanup goroutines.
	// It is derived from the active context and cancelled on seal/standby.
	scimCleanupCtx context.Context
	// scimCleanupCancel cancels all background SCIM client cleanup goroutines.
	scimCleanupCancel context.CancelFunc

	// scimCleanupNudge tracks running cleanup goroutines by clientID. The value
	// is a buffered channel (capacity 1) that can be sent to in order to wake
	// the goroutine early from its backoff sleep.
	scimCleanupNudge sync.Map // map[string]chan struct{}
}

type groupDiff struct {
	New        []*identity.Group
	Deleted    []*identity.Group
	Unmodified []*identity.Group
}

type casesensitivity struct {
	DisableLowerCasedNames bool `json:"disable_lower_cased_names"`
}

type LocalNode interface {
	ReplicationState() consts.ReplicationState
	HAState() consts.HAState
	HAStateWithLock() consts.HAState
	OperatorNamespacePath() string
}

var _ LocalNode = &Core{}

type BillingCounter interface {
	IncrementOidcTokenCount(validitySeconds float64, attr logical.MountAttribution)
}

var _ BillingCounter = &Core{}

type Namespacer interface {
	NamespaceByID(context.Context, string) (*namespace.Namespace, error)
	ListNamespaces(includePath bool) []*namespace.Namespace
}

var _ Namespacer = &Core{}

type TOTPPersister interface {
	PersistTOTPKey(ctx context.Context, configID string, entityID string, key string) error
}

var _ TOTPPersister = &Core{}

type GroupUpdater interface {
	SendGroupUpdate(ctx context.Context, group *identity.Group) error
}

var _ GroupUpdater = &Core{}

type TokenStorer interface {
	LookupToken(context.Context, string) (*logical.TokenEntry, error)
	CreateToken(context.Context, *logical.TokenEntry) error
}

var _ TokenStorer = &Core{}

type EntityCreator interface {
	CreateEntity(ctx context.Context) (*identity.Entity, error)
}

var _ EntityCreator = &Core{}

type MountLister interface {
	ListMounts() ([]*MountEntry, error)
	ListAuths() ([]*MountEntry, error)
}

var _ MountLister = &Core{}

// AgentRegistryCohortChecker reports whether an agent registry cohort exists,
// so the identity store can protect the group the cohort owns. The cohort's
// provider config is in the namespace identified by namespaceID.
type AgentRegistryCohortChecker interface {
	agentRegistryCohortExists(ctx context.Context, namespaceID string, cohort *identity.AgentRegistryCohort) (bool, error)
}

var _ AgentRegistryCohortChecker = &Core{}

// resolvedProfileRef describes the OAuth Resource Server profile that an alias
// profile reference ('profile_name', 'config_id' or a synthetic 'mount_accessor')
// resolved to.
type resolvedProfileRef struct {
	// Accessor is the profile's synthetic mount accessor.
	Accessor string
	// Issuer is the profile's configured issuer, normalized the same way a
	// caller-supplied issuer is. Aliases must record it because OAuth RS
	// authentication resolves entities by (issuer, external_id). It is empty for
	// profiles stored before issuer_id became a required field.
	Issuer string
	// Local is true when the backing profile has Local=true.
	Local bool
}

type SyntheticAliasAccessorValidator interface {
	// validateSyntheticAliasAccessor returns (valid, isLocal, err).
	// valid is true when the accessor is a known synthetic OAuth RS accessor.
	// isLocal is true when the backing profile has Local=true.
	validateSyntheticAliasAccessor(context.Context, string) (bool, bool, error)
	// generateSyntheticAliasAccessor returns (accessor, isLocal, err).
	// isLocal is true when the backing profile has Local=true.
	generateSyntheticAliasAccessor(context.Context, string) (string, bool, error)
	// resolveProfileNameToAccessor looks up an OAuth RS profile by name. ok is
	// false (and err is nil) when no profile with that name exists. On CE builds
	// it returns errProfileRefUnsupported, which callers surface as a request
	// error rather than a failure.
	resolveProfileNameToAccessor(ctx context.Context, profileName string) (ref resolvedProfileRef, ok bool, err error)
	// resolveConfigIDToAccessor looks up an OAuth RS profile by config ID. ok is
	// false (and err is nil) when no profile with that config ID exists. It
	// returns errInvalidProfileConfigID when configID is malformed, and
	// errProfileRefUnsupported on CE builds; callers surface both as request
	// errors rather than failures.
	resolveConfigIDToAccessor(ctx context.Context, configID string) (ref resolvedProfileRef, ok bool, err error)
	// resolveAccessorToProfileRef looks up the OAuth RS profile that a synthetic
	// mount accessor refers to. ok is false (and err is nil) when mountAccessor is
	// not a synthetic OAuth RS accessor, or names no profile in the request
	// namespace; both are ordinary outcomes for a caller-supplied accessor, so
	// neither is reported as an error. It always reports not-found on CE builds,
	// where synthetic accessors do not exist.
	resolveAccessorToProfileRef(ctx context.Context, mountAccessor string) (ref resolvedProfileRef, ok bool, err error)
}

var _ SyntheticAliasAccessorValidator = &Core{}

type Sealer interface {
	Shutdown() error
}

var _ Sealer = &Core{}
