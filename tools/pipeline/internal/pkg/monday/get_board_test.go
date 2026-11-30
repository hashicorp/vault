// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/stretchr/testify/require"
)

// TestGetBoardReq_Run verifies GetBoardReq.Run against an httptest server
// standing in for Monday.com. A board with a status column returns the labels
// in index order, a board with a subitems column returns the subitem board id,
// and a board without one returns an empty subitem board id. Malformed
// settings_str values are tolerated rather than failing the read. A board in
// the Main workspace (null workspace) is reported as such. A missing board
// returns ErrBoardNotFound, a 503 is retried using the retryDelay override, and
// a 401 is not retried.
func TestGetBoardReq_Run(t *testing.T) {
	t.Parallel()

	const (
		readBoardQuery = `query ($boardId:ID!){boards(ids: [$boardId], state: all){id,name,state,board_kind,items_count,updated_at,workspace{id,name},columns{id,title,type,settings_str}}}`

		boardID = "1111111111"

		// statusBoardResponse has a status column whose settings_str labels are
		// keyed by index, out of order and with an empty (unused) slot.
		statusBoardResponse = `{"data":{"boards":[{"id":"1111111111","name":"Release","state":"active","board_kind":"public","items_count":7,"updated_at":"2026-05-01T10:00:00Z","workspace":{"id":"9001","name":"Vault"},"columns":[` +
			`{"id":"name","title":"Name","type":"name","settings_str":"{}"},` +
			`{"id":"status","title":"Status","type":"status","settings_str":"{\"labels\":{\"2\":\"Done\",\"0\":\"Working on it\",\"1\":\"Stuck\",\"5\":\"\"},\"labels_colors\":{}}"}` +
			`]}]}}`

		subitemsBoardResponse = `{"data":{"boards":[{"id":"1111111111","name":"Release","state":"archived","board_kind":"private","items_count":0,"updated_at":"2026-05-02T10:00:00Z","workspace":null,"columns":[` +
			`{"id":"subitems","title":"Subitems","type":"subtasks","settings_str":"{\"boardIds\":[4444444444],\"hide_footer\":false}"}` +
			`]}]}}`

		noSubitemsBoardResponse = `{"data":{"boards":[{"id":"1111111111","name":"Plain","state":"active","board_kind":"share","items_count":1,"updated_at":"2026-05-03T10:00:00Z","workspace":{"id":"9001","name":"Vault"},"columns":[` +
			`{"id":"text","title":"Text","type":"text","settings_str":"{}"}` +
			`]}]}}`

		// malformedBoardResponse has settings_str values whose shape does not
		// match the column type.
		malformedBoardResponse = `{"data":{"boards":[{"id":"1111111111","name":"Odd","state":"active","board_kind":"public","items_count":0,"updated_at":"","workspace":{"id":"9001","name":"Vault"},"columns":[` +
			`{"id":"status","title":"Status","type":"status","settings_str":"not json"},` +
			`{"id":"status2","title":"Status 2","type":"status","settings_str":"{\"labels\":\"nope\"}"},` +
			`{"id":"subitems","title":"Subitems","type":"subtasks","settings_str":"{\"boardIds\":[]}"}` +
			`]}]}}`

		notFoundResponse = `{"data":{"boards":[]}}`
	)

	// wireRequest is the GraphQL request body that Run() sends to the server.
	type wireRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}

	// serverReply is one canned response from the fake Monday.com server.
	type serverReply struct {
		status int
		body   string
	}

	ok := func(body string) serverReply { return serverReply{status: 200, body: body} }
	httpErr := func(status int) serverReply { return serverReply{status: status, body: `{}`} }

	// run executes req against an httptest server that answers each request
	// with the next reply (the last reply repeats), and returns the result
	// along with every request the server saw.
	run := func(t *testing.T, req *GetBoardReq, replies []serverReply) (*GetBoardRes, []wireRequest, error) {
		t.Helper()

		var reqs []wireRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got wireRequest
			_ = json.NewDecoder(r.Body).Decode(&got)
			reqs = append(reqs, got)
			rep := replies[min(len(reqs)-1, len(replies)-1)]
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rep.status)
			_, _ = w.Write([]byte(rep.body))
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())
		res, err := req.Run(context.Background(), c)
		return res, reqs, err
	}

	statusRes := &GetBoardRes{
		BoardID:       boardID,
		Name:          "Release",
		State:         "active",
		BoardKind:     "public",
		WorkspaceID:   "9001",
		WorkspaceName: "Vault",
		ItemsCount:    7,
		UpdatedAt:     "2026-05-01T10:00:00Z",
		Columns: []BoardColumn{
			{ID: "name", Title: "Name", Type: "name"},
			{ID: "status", Title: "Status", Type: "status", Labels: []string{"Working on it", "Stuck", "Done"}},
		},
	}

	for name, tc := range map[string]struct {
		req          *GetBoardReq
		replies      []serverReply // the last reply repeats
		wantRequests int
		wantRes      *GetBoardRes
		wantErr      error  // checked with errors.Is
		wantErrMsg   string // checked with ErrorContains, for errors with no sentinel
	}{
		"status column: returns labels in index order": {
			req:          &GetBoardReq{BoardID: boardID},
			replies:      []serverReply{ok(statusBoardResponse)},
			wantRequests: 1,
			wantRes:      statusRes,
		},
		"subitems column: returns the subitem board id": {
			req:          &GetBoardReq{BoardID: boardID},
			replies:      []serverReply{ok(subitemsBoardResponse)},
			wantRequests: 1,
			wantRes: &GetBoardRes{
				BoardID:        boardID,
				Name:           "Release",
				State:          "archived",
				BoardKind:      "private",
				WorkspaceName:  MainWorkspaceName,
				UpdatedAt:      "2026-05-02T10:00:00Z",
				SubitemBoardID: "4444444444",
				Columns:        []BoardColumn{{ID: "subitems", Title: "Subitems", Type: "subtasks"}},
			},
		},
		"no subitems column: subitem board id is empty": {
			req:          &GetBoardReq{BoardID: boardID},
			replies:      []serverReply{ok(noSubitemsBoardResponse)},
			wantRequests: 1,
			wantRes: &GetBoardRes{
				BoardID:       boardID,
				Name:          "Plain",
				State:         "active",
				BoardKind:     "share",
				WorkspaceID:   "9001",
				WorkspaceName: "Vault",
				ItemsCount:    1,
				UpdatedAt:     "2026-05-03T10:00:00Z",
				Columns:       []BoardColumn{{ID: "text", Title: "Text", Type: "text"}},
			},
		},
		"malformed settings_str: no labels and no subitem board id": {
			req:          &GetBoardReq{BoardID: boardID},
			replies:      []serverReply{ok(malformedBoardResponse)},
			wantRequests: 1,
			wantRes: &GetBoardRes{
				BoardID:       boardID,
				Name:          "Odd",
				State:         "active",
				BoardKind:     "public",
				WorkspaceID:   "9001",
				WorkspaceName: "Vault",
				Columns: []BoardColumn{
					{ID: "status", Title: "Status", Type: "status"},
					{ID: "status2", Title: "Status 2", Type: "status"},
					{ID: "subitems", Title: "Subitems", Type: "subtasks"},
				},
			},
		},
		"not found: no boards returned": {
			req:          &GetBoardReq{BoardID: boardID},
			replies:      []serverReply{ok(notFoundResponse)},
			wantRequests: 1,
			wantErr:      ErrBoardNotFound,
		},
		"retry: HTTP 503 then success": {
			req:          &GetBoardReq{BoardID: boardID, retryDelay: time.Millisecond},
			replies:      []serverReply{httpErr(503), ok(statusBoardResponse)},
			wantRequests: 2,
			wantRes:      statusRes,
		},
		"no retry: HTTP 401": {
			req:          &GetBoardReq{BoardID: boardID, retryDelay: time.Millisecond},
			replies:      []serverReply{httpErr(401)},
			wantRequests: 1,
			wantErrMsg:   "boards query",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, reqs, err := run(t, tc.req, tc.replies)

			// Every request must be the same read query for the requested board.
			require.Len(t, reqs, tc.wantRequests)
			for _, got := range reqs {
				require.Equal(t, readBoardQuery, got.Query)
				require.Equal(t, map[string]any{"boardId": tc.req.BoardID}, got.Variables)
			}

			if tc.wantErr != nil || tc.wantErrMsg != "" {
				require.Nil(t, res)
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
				}
				require.ErrorContains(t, err, tc.wantErrMsg)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantRes, res)
		})
	}
}
