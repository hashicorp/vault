// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package vault

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFormatDiscoveredAddr validates that the string returned by formatDiscoveredAddr always respect the format `host:port`.
func TestFormatDiscoveredAddr(t *testing.T) {
	type TestCase struct {
		addr string
		port uint
		res  string
	}
	cases := []TestCase{
		{addr: "127.0.0.1", port: uint(8200), res: "127.0.0.1:8200"},
		{addr: "192.168.137.1:8201", port: uint(8200), res: "192.168.137.1:8201"},
		{addr: "fe80::aa5e:45ff:fe54:c6ce", port: uint(8200), res: "[fe80::aa5e:45ff:fe54:c6ce]:8200"},
		{addr: "::1", port: uint(8200), res: "[::1]:8200"},
		{addr: "[::1]", port: uint(8200), res: "[::1]:8200"},
		{addr: "[::1]:8201", port: uint(8200), res: "[::1]:8201"},
		{addr: "[fe80::aa5e:45ff:fe54:c6ce]", port: uint(8200), res: "[fe80::aa5e:45ff:fe54:c6ce]:8200"},
		{addr: "[fe80::aa5e:45ff:fe54:c6ce]:8201", port: uint(8200), res: "[fe80::aa5e:45ff:fe54:c6ce]:8201"},
	}
	for i, c := range cases {
		res := formatDiscoveredAddr(c.addr, c.port)
		if res != c.res {
			t.Errorf("case %d result shoud be \"%s\" but is \"%s\"", i, c.res, res)
		}
	}
}

// TestValidateRaftChallenge verifies that a joining node only answers a decrypted
// bootstrap challenge of exactly 16 bytes and rejects values of any other size.
func TestValidateRaftChallenge(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		plaintext []byte
		wantErr   bool
	}{
		"challenge":      {plaintext: bytes.Repeat([]byte{0x01}, answerSize)},
		"48 bytes":       {plaintext: bytes.Repeat([]byte{0x02}, 48), wantErr: true},
		"32 bytes":       {plaintext: bytes.Repeat([]byte{0x02}, 32), wantErr: true},
		"one byte long":  {plaintext: bytes.Repeat([]byte{0x01}, answerSize+1), wantErr: true},
		"one byte short": {plaintext: bytes.Repeat([]byte{0x01}, answerSize-1), wantErr: true},
		"empty":          {plaintext: nil, wantErr: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := validateRaftChallenge(tc.plaintext)
			if tc.wantErr {
				require.ErrorContains(t, err, "invalid raft bootstrap challenge")
				return
			}
			require.NoError(t, err)
		})
	}
}
