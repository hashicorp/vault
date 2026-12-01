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

// TestGetItemIDReq_Run verifies GetItemIDReq.Run against a minimal httptest
// server standing in for Monday.com, for both the --board-id and --parent-id
// lookups. It asserts the exact query and variables sent on the wire, that the
// response is mapped into ItemID and BoardID (the board path echoes the
// requested board, the parent path returns the subitem board), that duplicate
// names return the first match, that names are matched exactly (including
// whitespace), and that a missing board, parent or item, a GraphQL error in a
// 200 response, and an HTTP error each return an error. The board lookup
// retries a 500, the parent lookup does not.
func TestGetItemIDReq_Run(t *testing.T) {
	t.Parallel()

	const (
		// The queries that Run() should be sending for the different cases
		boardQuery  = `query ($boardId:ID!$queryParams:ItemsQuery!){boards(ids:[$boardId]){items_page(limit:100, query_params:$queryParams){cursor,items{id,name}}}}`
		parentQuery = `query ($parentId:ID!){items(ids:[$parentId]){subitems{id,name,board{id}}}}`

		// Response bodies for the different cases. missingBoardResponse,
		// noSubitemsResponse, missingParentResponse and unauthorizedResponse
		// were captured from the Monday.com API with request IDs
		// replaced by a fake value. The rest are hand-written placeholders
		// shaped like Monday's responses.
		missingBoardResponse  = `{"data":{"boards":[]},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		noSubitemsResponse    = `{"data":{"items":[{"subitems":[]}]},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		missingParentResponse = `{"data":{"items":[]},"extensions":{"request_id":"00000000-0000-0000-0000-000000000000"}}`
		unauthorizedResponse  = `{"errors":["Not Authenticated"]}`

		boardResponse = `{"data":{"boards":[{"items_page":{"items":[
			{"id":"111","name":"Other item"},
			{"id":"222","name":"Release Checklist"},
			{"id":"333","name":"Release Checklist"}
		]}}]}}`

		parentResponse = `{"data":{"items":[{"subitems":[
			{"id":"11858417779","name":"Another subitem","board":{"id":"18410441433"}},
			{"id":"11858417780","name":"If updating,  update the Go Version for CE","board":{"id":"18410441433"}},
			{"id":"11858417781","name":"If updating,  update the Go Version for CE","board":{"id":"18410441433"}}
		]}]}}`
	)

	// wireRequest is the GraphQL request body that Run() sends to the server.
	type wireRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}

	// lookup runs req against an httptest server that replies with status and
	// body, and returns the result along with every request the server saw.
	lookup := func(t *testing.T, req *GetItemIDReq, status int, body string) (*GetItemIDRes, []wireRequest, error) {
		t.Helper()
		var reqs []wireRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got wireRequest
			_ = json.NewDecoder(r.Body).Decode(&got)
			reqs = append(reqs, got)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())
		res, err := req.Run(context.Background(), c)
		return res, reqs, err
	}

	boardReq := func(itemName string) *GetItemIDReq {
		return &GetItemIDReq{BoardID: "1010222", ItemName: itemName, retryDelay: time.Millisecond}
	}
	parentReq := func(itemName string) *GetItemIDReq {
		return &GetItemIDReq{ParentID: "5050606", ItemName: itemName}
	}

	boardVars := func(itemName string) map[string]any {
		return map[string]any{
			"boardId": "1010222",
			"queryParams": map[string]any{"rules": []any{map[string]any{
				"column_id":     "name",
				"compare_value": []any{itemName},
				"operator":      "any_of",
			}}},
		}
	}
	parentVars := map[string]any{"parentId": "5050606"}

	for name, tc := range map[string]struct {
		req       *GetItemIDReq
		status    int
		body      string
		wantQuery string
		wantVars  map[string]any
		wantItem  string
		wantBoard string
		wantErr   string
	}{
		"board: matching item": {
			req: boardReq("Other item"), status: 200, body: boardResponse,
			wantQuery: boardQuery, wantVars: boardVars("Other item"), wantItem: "111", wantBoard: "1010222",
		},
		"board: duplicate names return first match": {
			req: boardReq("Release Checklist"), status: 200, body: boardResponse,
			wantQuery: boardQuery, wantVars: boardVars("Release Checklist"), wantItem: "222", wantBoard: "1010222",
		},
		"board: item not found": {
			req: boardReq("Missing"), status: 200, body: boardResponse,
			wantQuery: boardQuery, wantVars: boardVars("Missing"), wantErr: "couldn't find id for item Missing",
		},
		"board: different whitespace does not match": {
			req: boardReq("Release  Checklist"), status: 200, body: boardResponse,
			wantQuery: boardQuery, wantVars: boardVars("Release  Checklist"), wantErr: "couldn't find id for item Release  Checklist",
		},
		"board: server near-miss is rejected by exact match": {
			req: boardReq("release checklist"), status: 200, body: boardResponse,
			wantQuery: boardQuery, wantVars: boardVars("release checklist"), wantErr: "couldn't find id for item release checklist",
		},
		"board: board not found": {
			req: boardReq("Release Checklist"), status: 200, body: missingBoardResponse,
			wantQuery: boardQuery, wantVars: boardVars("Release Checklist"), wantErr: "board not found: board 1010222",
		},
		"board: graphql error in 200 response": {
			req: boardReq("Release Checklist"), status: 200, body: `{"errors":[{"message":"Not authenticated"}]}`,
			wantQuery: boardQuery, wantVars: boardVars("Release Checklist"), wantErr: "Not authenticated",
		},
		"board: HTTP 401": {
			req: boardReq("Release Checklist"), status: 401, body: unauthorizedResponse,
			wantQuery: boardQuery, wantVars: boardVars("Release Checklist"), wantErr: "querying item by item-name",
		},
		"board: HTTP 500": {
			req: boardReq("Release Checklist"), status: 500, body: `{}`,
			wantQuery: boardQuery, wantVars: boardVars("Release Checklist"), wantErr: "querying item by item-name",
		},
		"parent: matching subitem": {
			req: parentReq("Another subitem"), status: 200, body: parentResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantItem: "11858417779", wantBoard: "18410441433",
		},
		"parent: duplicate names return first match": {
			req: parentReq("If updating,  update the Go Version for CE"), status: 200, body: parentResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantItem: "11858417780", wantBoard: "18410441433",
		},
		"parent: different whitespace does not match": {
			req: parentReq("If updating, update the Go Version for CE"), status: 200, body: parentResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "couldn't find subitem",
		},
		"parent: subitem not found": {
			req: parentReq("Missing"), status: 200, body: parentResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "couldn't find subitem Missing under parent item 5050606",
		},
		"parent: no subitems": {
			req: parentReq("If updating,  update the Go Version for CE"), status: 200, body: noSubitemsResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "couldn't find subitem",
		},
		"parent: parent not found": {
			req: parentReq("If updating,  update the Go Version for CE"), status: 200, body: missingParentResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "parent item 5050606 not found",
		},
		"parent: graphql error in 200 response": {
			req: parentReq("If updating,  update the Go Version for CE"), status: 200, body: `{"errors":[{"message":"Item not found"}]}`,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "Item not found",
		},
		"parent: HTTP 401": {
			req: parentReq("If updating,  update the Go Version for CE"), status: 401, body: unauthorizedResponse,
			wantQuery: parentQuery, wantVars: parentVars, wantErr: "querying subitem by parent-id",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			res, reqs, err := lookup(t, tc.req, tc.status, tc.body)

			// The board lookup retries a 500, the parent lookup does not.
			wantReqs := 1
			if tc.status == 500 && tc.req.ParentID == "" {
				wantReqs = 5
			}
			require.Len(t, reqs, wantReqs)
			// Make sure the correct query and variables are sent given either the board-id or parent-id request
			require.Equal(t, tc.wantQuery, reqs[0].Query)
			require.Equal(t, tc.wantVars, reqs[0].Variables)

			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			// Make sure server sends back correct ItemID
			require.Equal(t, tc.wantItem, res.ItemID)
			// Make sure server sends back correct BoardID
			require.Equal(t, tc.wantBoard, res.BoardID)
		})
	}
}

// TestGetItemIDReq_Run_Pagination verifies that get-item-id follows the page
// cursor when the first page of server-side name matches has no exact match,
// and stops fetching once an exact match is found.
func TestGetItemIDReq_Run_Pagination(t *testing.T) {
	t.Parallel()

	const (
		page1 = `{"data":{"boards":[{"items_page":{"cursor":"CUR1","items":[{"id":"111","name":"release checklist"}]}}]}}`
		page2 = `{"data":{"next_items_page":{"cursor":null,"items":[{"id":"222","name":"Release Checklist"}]}}}`
	)

	type wireRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}

	run := func(t *testing.T, name string, replies []string) (*GetItemIDRes, []wireRequest, error) {
		t.Helper()
		var reqs []wireRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got wireRequest
			_ = json.NewDecoder(r.Body).Decode(&got)
			reqs = append(reqs, got)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(replies[min(len(reqs)-1, len(replies)-1)]))
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())
		res, err := (&GetItemIDReq{BoardID: "1010222", ItemName: name}).Run(context.Background(), c)
		return res, reqs, err
	}

	t.Run("match on first page does not fetch more", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, "release checklist", []string{page1, page2})
		require.NoError(t, err)
		require.Equal(t, "111", res.ItemID)
		require.Len(t, reqs, 1)
	})

	t.Run("match on second page", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, "Release Checklist", []string{page1, page2})
		require.NoError(t, err)
		require.Equal(t, "222", res.ItemID)
		require.Len(t, reqs, 2)
		require.Contains(t, reqs[1].Query, "next_items_page(limit:100, cursor:$cursor)")
		require.Equal(t, "CUR1", reqs[1].Variables["cursor"])
	})

	t.Run("no match after the last page", func(t *testing.T) {
		t.Parallel()

		_, reqs, err := run(t, "Missing", []string{page1, page2})
		require.ErrorContains(t, err, "couldn't find id for item Missing")
		require.Len(t, reqs, 2)
	})
}

// TestGetItemIDReq_Run_Unique verifies that Unique reads every page and fails,
// listing the ids, when more than one item has the exact name.
func TestGetItemIDReq_Run_Unique(t *testing.T) {
	t.Parallel()

	const (
		page1 = `{"data":{"boards":[{"items_page":{"cursor":"CUR1","items":[{"id":"111","name":"Release Checklist"},{"id":"112","name":"release checklist"}]}}]}}`
		dup   = `{"data":{"next_items_page":{"cursor":null,"items":[{"id":"222","name":"Release Checklist"}]}}}`
		none  = `{"data":{"next_items_page":{"cursor":null,"items":[]}}}`
	)

	run := func(t *testing.T, replies []string) (*GetItemIDRes, int, error) {
		t.Helper()
		var n int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(replies[min(n-1, len(replies)-1)]))
		}))
		t.Cleanup(srv.Close)
		c := graphql.NewClient(srv.URL, srv.Client())
		res, err := (&GetItemIDReq{BoardID: "1010222", ItemName: "Release Checklist", Unique: true}).Run(context.Background(), c)
		return res, n, err
	}

	t.Run("duplicates across pages are an error listing ids", func(t *testing.T) {
		t.Parallel()

		res, n, err := run(t, []string{page1, dup})
		require.Nil(t, res)
		require.Equal(t, 2, n)
		require.ErrorContains(t, err, `2 items are named "Release Checklist" on board 1010222, ids: 111, 222`)
	})

	t.Run("a single match is returned after reading every page", func(t *testing.T) {
		t.Parallel()

		res, n, err := run(t, []string{page1, none})
		require.NoError(t, err)
		require.Equal(t, 2, n)
		require.Equal(t, "111", res.ItemID)
	})
}
