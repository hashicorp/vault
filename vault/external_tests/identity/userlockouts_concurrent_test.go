// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package identity

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/hashicorp/vault/api"
	"github.com/hashicorp/vault/helper/testhelpers/minimal"
	"github.com/hashicorp/vault/sdk/helper/docker"
	"github.com/stretchr/testify/require"
)

// lockoutLoginPayload builds a login request body. When valid is false the
// credential is wrong, and attempt makes each wrong credential distinct.
type lockoutLoginPayload func(valid bool, attempt int) map[string]any

// lockoutAuthMethod describes an auth method that supports user lockout.
type lockoutAuthMethod struct {
	mountType string

	// configure prepares a newly enabled mount for auth methods that need
	// configuration before logins work.
	configure func(t *testing.T, admin *api.Client, mount string)

	// newIdentity creates an identity that can log in, and returns its login
	// path and login payload. Each round gets a distinct identity.
	newIdentity func(t *testing.T, admin *api.Client, mount string, round int) (string, lockoutLoginPayload)
}

var appRoleLockoutMethod = lockoutAuthMethod{
	mountType: "approle",
	newIdentity: func(t *testing.T, admin *api.Client, mount string, round int) (string, lockoutLoginPayload) {
		t.Helper()

		role := fmt.Sprintf("round-%d", round)
		_, err := admin.Logical().WriteWithContext(t.Context(), "auth/"+mount+"/role/"+role, map[string]any{"token_policies": "default"})
		require.NoError(t, err)
		roleIDSecret, err := admin.Logical().ReadWithContext(t.Context(), "auth/"+mount+"/role/"+role+"/role-id")
		require.NoError(t, err)
		secretIDSecret, err := admin.Logical().WriteWithContext(t.Context(), "auth/"+mount+"/role/"+role+"/secret-id", nil)
		require.NoError(t, err)

		roleID := roleIDSecret.Data["role_id"].(string)
		secretID := secretIDSecret.Data["secret_id"].(string)
		return "auth/" + mount + "/login", func(valid bool, attempt int) map[string]any {
			if valid {
				return map[string]any{"role_id": roleID, "secret_id": secretID}
			}
			return map[string]any{"role_id": roleID, "secret_id": fmt.Sprintf("invalid-%d", attempt)}
		}
	},
}

var userpassLockoutMethod = lockoutAuthMethod{
	mountType: "userpass",
	newIdentity: func(t *testing.T, admin *api.Client, mount string, round int) (string, lockoutLoginPayload) {
		t.Helper()

		const password = "correct-horse-battery-staple"
		user := fmt.Sprintf("round-%d", round)
		_, err := admin.Logical().WriteWithContext(t.Context(), "auth/"+mount+"/users/"+user, map[string]any{"password": password})
		require.NoError(t, err)

		return "auth/" + mount + "/login/" + user, func(valid bool, attempt int) map[string]any {
			if valid {
				return map[string]any{"password": password}
			}
			return map[string]any{"password": fmt.Sprintf("invalid-%d", attempt)}
		}
	},
}

// concurrentLockoutScenario describes bursts of concurrent failed logins.
type concurrentLockoutScenario struct {
	admin *api.Client

	// loginClients send the login requests. Requests are spread across them,
	// so that a cluster test can mix the active node and performance standbys.
	loginClients []*api.Client

	// waitForStandbys, when set, runs after each setup step and before logins
	// are sent, so that standbys can see what the setup created.
	waitForStandbys func(t *testing.T)

	method    lockoutAuthMethod
	mount     string
	threshold int
	rounds    int
}

func (s concurrentLockoutScenario) syncStandbys(t *testing.T) {
	t.Helper()

	if s.waitForStandbys != nil {
		s.waitForStandbys(t)
	}
}

// DoTestConcurrentFailedLoginsLockIdentity runs the following once per round.
// It creates a fresh identity on a mount whose lockout threshold equals the
// number of failed logins, and sends that many wrong credentials at the same
// time. Every one must be rejected as an invalid credential. The identity must
// then be locked, so a login with the correct credential is rejected. A lost
// update leaves the failure count below the threshold and lets that login
// succeed.
func DoTestConcurrentFailedLoginsLockIdentity(t *testing.T, s concurrentLockoutScenario) {
	t.Helper()

	enableAuthMountWithLockout(t, s.admin, s.method, s.mount, s.threshold, "")
	s.syncStandbys(t)

	for round := range s.rounds {
		loginPath, payload := s.method.newIdentity(t, s.admin, s.mount, round)
		s.syncStandbys(t)

		errs := sendConcurrentLogins(t, s.loginClients, loginPath, s.threshold, func(attempt int) map[string]any {
			return payload(false, attempt)
		})
		for attempt, err := range errs {
			requireHTTPStatus(t, err, http.StatusBadRequest, "round %d attempt %d: expected an invalid credential response", round, attempt)
		}

		_, err := s.loginClients[0].Logical().WriteWithContext(t.Context(), loginPath, payload(true, 0))
		requireHTTPStatus(t, err, http.StatusForbidden,
			"round %d: the correct credential was accepted after %d concurrent failed logins, so failures were lost and the identity was not locked",
			round, s.threshold)
	}
}

// TestUserLockout_ConcurrentFailedLogins verifies that failed logins sent at
// the same time are all counted toward the user lockout threshold. Counting
// them with a separate read and write loses updates, which leaves the identity
// unlocked and lets an attacker make more guesses than the threshold allows.
func TestUserLockout_ConcurrentFailedLogins(t *testing.T) {
	t.Parallel()

	cluster := minimal.NewTestSoloCluster(t, nil)
	admin := cluster.Cores[0].Client
	loginClients := []*api.Client{loginClientWithoutToken(t, admin)}

	// Lost updates depend on timing, so a round can pass by chance. The number
	// of rounds and the burst size are chosen per auth method to make that
	// unlikely without making the test slow.
	tests := []struct {
		method    lockoutAuthMethod
		threshold int
		rounds    int
	}{
		// AppRole rejects a wrong secret ID quickly, so a large burst packs
		// many failures into a small window.
		{method: appRoleLockoutMethod, threshold: 200, rounds: 30},
		// Userpass checks passwords with bcrypt, which makes large bursts slow.
		{method: userpassLockoutMethod, threshold: 30, rounds: 3},
	}
	for _, tt := range tests {
		t.Run(tt.method.mountType, func(t *testing.T) {
			DoTestConcurrentFailedLoginsLockIdentity(t, concurrentLockoutScenario{
				admin:        admin,
				loginClients: loginClients,
				method:       tt.method,
				mount:        tt.method.mountType,
				threshold:    tt.threshold,
				rounds:       tt.rounds,
			})
		})
	}
}

// TestUserLockout_ConcurrentFailedLogins_LDAP verifies concurrent failed
// logins are all counted for the LDAP auth method, which derives the lockout
// identity from the submitted username. It needs Docker and is skipped on ARM.
func TestUserLockout_ConcurrentFailedLogins_LDAP(t *testing.T) {
	t.Parallel()

	cleanup, cfg := docker.PrepareLDAPTestContainer(t, docker.DefaultLDAPVersion)
	t.Cleanup(cleanup)

	cluster := minimal.NewTestSoloCluster(t, nil)
	admin := cluster.Cores[0].Client

	users := []struct{ name, password string }{
		{name: "Philip J. Fry", password: "fry"},
		{name: "hermes conrad", password: "hermes"},
	}
	method := lockoutAuthMethod{
		mountType: "ldap",
		configure: func(t *testing.T, admin *api.Client, mount string) {
			t.Helper()

			_, err := admin.Logical().WriteWithContext(t.Context(), "auth/"+mount+"/config", map[string]any{
				"url":       cfg.Url,
				"userattr":  cfg.UserAttr,
				"userdn":    cfg.UserDN,
				"groupdn":   cfg.GroupDN,
				"groupattr": cfg.GroupAttr,
				"binddn":    cfg.BindDN,
				"bindpass":  cfg.BindPassword,
			})
			require.NoError(t, err)
		},
		newIdentity: func(t *testing.T, admin *api.Client, mount string, round int) (string, lockoutLoginPayload) {
			t.Helper()

			user := users[round]
			return "auth/" + mount + "/login/" + user.name, func(valid bool, attempt int) map[string]any {
				if valid {
					return map[string]any{"password": user.password}
				}
				return map[string]any{"password": fmt.Sprintf("invalid-%d", attempt)}
			}
		},
	}

	DoTestConcurrentFailedLoginsLockIdentity(t, concurrentLockoutScenario{
		admin:        admin,
		loginClients: []*api.Client{loginClientWithoutToken(t, admin)},
		method:       method,
		mount:        "ldap",
		threshold:    50,
		rounds:       len(users),
	})
}

// TestUserLockout_ConcurrentFailedAndSuccessfulLogins verifies that successful
// logins, which clear the failure count, can run at the same time as failed
// logins for the same identity. No request may deadlock or fail with a server
// error, and failure counting must keep working afterwards. Service and batch
// tokens clear the failure count in different places, so both are covered.
func TestUserLockout_ConcurrentFailedAndSuccessfulLogins(t *testing.T) {
	t.Parallel()

	const (
		threshold = 50
		failures  = 100
		successes = 20
	)

	cluster := minimal.NewTestSoloCluster(t, nil)
	admin := cluster.Cores[0].Client
	login := loginClientWithoutToken(t, admin)

	for _, tokenType := range []string{"service", "batch"} {
		t.Run(tokenType, func(t *testing.T) {
			mount := "approle-" + tokenType
			enableAuthMountWithLockout(t, admin, appRoleLockoutMethod, mount, threshold, tokenType)
			loginPath, payload := appRoleLockoutMethod.newIdentity(t, admin, mount, 0)

			errs := make([]error, failures+successes)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range failures + successes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, errs[i] = login.Logical().WriteWithContext(t.Context(), loginPath, payload(i >= failures, i))
				}()
			}
			close(start)
			wg.Wait()

			for i, err := range errs {
				if i >= failures && err == nil {
					// A correct credential is accepted unless the identity is already locked.
					continue
				}
				var respErr *api.ResponseError
				require.ErrorAs(t, err, &respErr)
				if i >= failures {
					require.Equal(t, http.StatusForbidden, respErr.StatusCode)
					continue
				}
				require.Contains(t, []int{http.StatusBadRequest, http.StatusForbidden}, respErr.StatusCode)
			}

			// The final state depends on how the requests interleaved, but every
			// further failure is counted. So after threshold more failed logins the
			// identity is locked, and a login with the correct credential is rejected.
			for attempt := range threshold {
				_, err := login.Logical().WriteWithContext(t.Context(), loginPath, payload(false, failures+successes+attempt))
				var respErr *api.ResponseError
				require.ErrorAs(t, err, &respErr)
				require.Contains(t, []int{http.StatusBadRequest, http.StatusForbidden}, respErr.StatusCode)
			}
			_, err := login.Logical().WriteWithContext(t.Context(), loginPath, payload(true, 0))
			requireHTTPStatus(t, err, http.StatusForbidden, "identity was not locked after %d further failed logins", threshold)
		})
	}
}

// enableAuthMountWithLockout enables an auth method on mount and sets its user
// lockout threshold and, when not empty, its token type. The lockout duration
// and counter reset are long enough that neither can expire during a test.
func enableAuthMountWithLockout(t *testing.T, admin *api.Client, method lockoutAuthMethod, mount string, threshold int, tokenType string) {
	t.Helper()

	require.NoError(t, admin.Sys().EnableAuthWithOptions(mount, &api.EnableAuthOptions{Type: method.mountType}))
	if method.configure != nil {
		method.configure(t, admin, mount)
	}
	require.NoError(t, admin.Sys().TuneMount("auth/"+mount, api.MountConfigInput{
		TokenType: tokenType,
		UserLockoutConfig: &api.UserLockoutConfigInput{
			LockoutThreshold:            strconv.Itoa(threshold),
			LockoutDuration:             "1h",
			LockoutCounterResetDuration: "1h",
		},
	}))
}

// loginClientWithoutToken returns a copy of client that sends requests
// without a token, as a login request would.
func loginClientWithoutToken(t *testing.T, client *api.Client) *api.Client {
	t.Helper()

	c, err := client.Clone()
	require.NoError(t, err)
	c.ClearToken()
	return c
}

// sendConcurrentLogins sends n login requests at the same time, spread
// round-robin across clients, and returns the error for each request.
func sendConcurrentLogins(t *testing.T, clients []*api.Client, loginPath string, n int, payload func(attempt int) map[string]any) []error {
	t.Helper()

	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for attempt := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[attempt] = clients[attempt%len(clients)].Logical().WriteWithContext(t.Context(), loginPath, payload(attempt))
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

// requireHTTPStatus fails the test unless err is an API error with the given
// HTTP status code.
func requireHTTPStatus(t *testing.T, err error, status int, msgAndArgs ...any) {
	t.Helper()

	require.Error(t, err, msgAndArgs...)
	var respErr *api.ResponseError
	require.ErrorAs(t, err, &respErr, msgAndArgs...)
	require.Equal(t, status, respErr.StatusCode, msgAndArgs...)
}
