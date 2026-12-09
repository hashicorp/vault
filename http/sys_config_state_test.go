// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package http

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
	server "github.com/hashicorp/vault/helper/serverconfig"
	"github.com/hashicorp/vault/internalshared/configutil"
	"github.com/hashicorp/vault/vault"
)

func TestSysConfigState_Sanitized(t *testing.T) {
	cases := []struct {
		name                    string
		storageConfig           *server.Storage
		haStorageConfig         *server.Storage
		expectedStorageOutput   map[string]interface{}
		expectedHAStorageOutput map[string]interface{}
	}{
		{
			name: "raft storage",
			storageConfig: &server.Storage{
				Type:              "raft",
				RedirectAddr:      "http://127.0.0.1:8200",
				ClusterAddr:       "http://127.0.0.1:8201",
				DisableClustering: false,
				Config: map[string]string{
					"path":           "/storage/path/raft",
					"node_id":        "raft1",
					"max_entry_size": "2097152",
				},
			},
			haStorageConfig: nil,
			expectedStorageOutput: map[string]interface{}{
				"type":               "raft",
				"redirect_addr":      "http://127.0.0.1:8200",
				"cluster_addr":       "http://127.0.0.1:8201",
				"disable_clustering": false,
				"raft": map[string]interface{}{
					"path":           "/storage/path/raft",
					"node_id":        "raft1",
					"max_entry_size": "2097152",
				},
			},
			expectedHAStorageOutput: nil,
		},
		{
			name: "raft storage omits retry_join",
			storageConfig: &server.Storage{
				Type: "raft",
				Config: map[string]string{
					"max_entry_size": "2097152",
					"retry_join":     `[{"leader_api_addr":"https://join-marker.invalid:8200"}]`,
				},
			},
			expectedStorageOutput: map[string]interface{}{
				"type":               "raft",
				"redirect_addr":      "",
				"cluster_addr":       "",
				"disable_clustering": false,
				"raft": map[string]interface{}{
					"max_entry_size": "2097152",
				},
			},
		},
		{
			name: "raft storage exposes only approved params",
			storageConfig: &server.Storage{
				Type:              "raft",
				RedirectAddr:      "http://127.0.0.1:8200",
				ClusterAddr:       "http://127.0.0.1:8201",
				DisableClustering: false,
				Config: map[string]string{
					"path":           "/storage/path/raft",
					"node_id":        "raft1",
					"log_store":      "wal",
					"raft_wal":       "true",
					"max_entry_size": "2097152",
					"max_mount_and_namespace_table_entry_size": "1048576",
					"performance_multiplier":                   "2",
					"trailing_logs":                            "1000",
					"snapshot_threshold":                       "8192",
					"snapshot_interval":                        "120s",
					"apply_delay":                              "5ms",
					"snapshot_delay":                           "10ms",
					"raft_log_verifier_enabled":                "true",
					"raft_log_verification_interval":           "30s",
					"autopilot_reconcile_interval":             "10s",
					"autopilot_update_interval":                "2s",
					"autopilot_upgrade_version":                "1.2.3",
					"autopilot_redundancy_zone":                "zone-a",
					"retry_join_as_non_voter":                  "true",
					// not approved params, should be omitted
					"retry_join":          `[{"leader_api_addr":"https://join-marker.invalid:8200","leader_client_cert":"cert-marker"}]`,
					"leader_ca_cert_file": "ca-marker",
					"leader_client_key":   "key-marker",
					"autopilot":           "autopilot-marker",
					"future_raft_setting": "future-marker",
				},
			},
			expectedStorageOutput: map[string]interface{}{
				"type":               "raft",
				"redirect_addr":      "http://127.0.0.1:8200",
				"cluster_addr":       "http://127.0.0.1:8201",
				"disable_clustering": false,
				"raft": map[string]interface{}{
					"path":           "/storage/path/raft",
					"node_id":        "raft1",
					"log_store":      "wal",
					"raft_wal":       "true",
					"max_entry_size": "2097152",
					"max_mount_and_namespace_table_entry_size": "1048576",
					"performance_multiplier":                   "2",
					"trailing_logs":                            "1000",
					"snapshot_threshold":                       "8192",
					"snapshot_interval":                        "120s",
					"apply_delay":                              "5ms",
					"snapshot_delay":                           "10ms",
					"raft_log_verifier_enabled":                "true",
					"raft_log_verification_interval":           "30s",
					"autopilot_reconcile_interval":             "10s",
					"autopilot_update_interval":                "2s",
					"autopilot_upgrade_version":                "1.2.3",
					"autopilot_redundancy_zone":                "zone-a",
					"retry_join_as_non_voter":                  "true",
				},
			},
		},
		{
			name: "inmem storage, no HA storage",
			storageConfig: &server.Storage{
				Type:              "inmem",
				RedirectAddr:      "http://127.0.0.1:8200",
				ClusterAddr:       "http://127.0.0.1:8201",
				DisableClustering: false,
			},
			haStorageConfig: nil,
			expectedStorageOutput: map[string]interface{}{
				"type":               "inmem",
				"redirect_addr":      "http://127.0.0.1:8200",
				"cluster_addr":       "http://127.0.0.1:8201",
				"disable_clustering": false,
			},
			expectedHAStorageOutput: nil,
		},
		{
			name: "inmem storage, raft HA storage",
			storageConfig: &server.Storage{
				Type:              "inmem",
				RedirectAddr:      "http://127.0.0.1:8200",
				ClusterAddr:       "http://127.0.0.1:8201",
				DisableClustering: false,
			},
			haStorageConfig: &server.Storage{
				Type:              "raft",
				RedirectAddr:      "http://127.0.0.1:8200",
				ClusterAddr:       "http://127.0.0.1:8201",
				DisableClustering: false,
				Config: map[string]string{
					"path":           "/storage/path/raft",
					"node_id":        "raft1",
					"max_entry_size": "2097152",
				},
			},
			expectedStorageOutput: map[string]interface{}{
				"type":               "inmem",
				"redirect_addr":      "http://127.0.0.1:8200",
				"cluster_addr":       "http://127.0.0.1:8201",
				"disable_clustering": false,
			},
			expectedHAStorageOutput: map[string]interface{}{
				"type":               "raft",
				"redirect_addr":      "http://127.0.0.1:8200",
				"cluster_addr":       "http://127.0.0.1:8201",
				"disable_clustering": false,
				"raft": map[string]interface{}{
					"max_entry_size": "2097152",
				},
			},
		},
	}

	for _, tc := range cases {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var resp *http.Response
			confRaw := &server.Config{
				Storage:   tc.storageConfig,
				HAStorage: tc.haStorageConfig,
				SharedConfig: &configutil.SharedConfig{
					Listeners: []*configutil.Listener{
						{
							Type:    "tcp",
							Address: "127.0.0.1",
						},
					},
				},
			}

			conf := &vault.CoreConfig{
				RawConfig: confRaw,
			}

			core, _, token := vault.TestCoreUnsealedWithConfig(t, conf)
			ln, addr := TestServer(t, core)
			defer ln.Close()
			TestServerAuth(t, addr, token)

			resp = testHttpGet(t, token, addr+"/v1/sys/config/state/sanitized")
			testResponseStatus(t, resp, 200)

			var actual map[string]interface{}
			var expected map[string]interface{}

			configResp := map[string]interface{}{
				"api_addr":                            "",
				"cache_size":                          json.Number("0"),
				"cluster_addr":                        "",
				"cluster_cipher_suites":               "",
				"cluster_name":                        "",
				"default_lease_ttl":                   json.Number("0"),
				"default_max_request_duration":        json.Number("0"),
				"disable_cache":                       false,
				"disable_clustering":                  false,
				"disable_goroutine_trace_dump":        false,
				"disable_indexing":                    false,
				"disable_mlock":                       false,
				"disable_performance_standby":         false,
				"disable_printable_check":             false,
				"disable_sealwrap":                    false,
				"experiments":                         nil,
				"raw_storage_endpoint":                false,
				"detect_deadlocks":                    "",
				"introspection_endpoint":              false,
				"disable_sentinel_trace":              false,
				"enable_ui":                           false,
				"log_format":                          "",
				"log_level":                           "",
				"max_lease_ttl":                       json.Number("0"),
				"pid_file":                            "",
				"plugin_directory":                    "",
				"plugin_tmpdir":                       "",
				"plugin_file_uid":                     json.Number("0"),
				"plugin_file_permissions":             json.Number("0"),
				"enable_response_header_hostname":     false,
				"enable_response_header_raft_node_id": false,
				"log_requests_level":                  "",
				"listeners": []interface{}{
					map[string]interface{}{
						"config": nil,
						"type":   "tcp",
					},
				},
				"storage":                        tc.expectedStorageOutput,
				"administrative_namespace_path":  "",
				"operator_namespace_path":        "",
				"imprecise_lease_role_tracking":  false,
				"enable_post_unseal_trace":       false,
				"post_unseal_trace_directory":    "",
				"remove_irrevocable_lease_after": json.Number("0"),
				"allow_audit_log_prefixing":      false,
				"enable_unauthenticated_access":  nil,
				"deny_slash_in_templated_paths":  false,
				"disable_billing_metrics":        false,
			}

			if tc.expectedHAStorageOutput != nil {
				configResp["ha_storage"] = tc.expectedHAStorageOutput
			}

			expected = map[string]interface{}{
				"lease_id":       "",
				"renewable":      false,
				"lease_duration": json.Number("0"),
				"wrap_info":      nil,
				"warnings":       nil,
				"auth":           nil,
				"data":           configResp,
				"mount_type":     "system",
			}

			testResponseBody(t, resp, &actual)
			expected["request_id"] = actual["request_id"]

			if diff := cmp.Diff(actual, expected); len(diff) > 0 {
				t.Fatalf("bad mismatch response body: diff: %v", diff)
			}
		})
	}
}
