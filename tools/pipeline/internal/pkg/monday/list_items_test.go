// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/stretchr/testify/require"
)

// TestListItemsReq_Run verifies ListItemsReq.Run against an httptest server
// standing in for Monday.com. A board with two pages returns every item in
// order and the second request carries the cursor. ids-only asks the API for
// ids and never for column values. --group-id sends a group rule. An empty
// board returns an empty list and a missing board returns ErrBoardNotFound. A
// 503 is retried using the retryDelay override and a 401 is not retried.
func TestListItemsReq_Run(t *testing.T) {
	t.Parallel()

	const (
		page1 = `{"data":{"boards":[{"items_page":{"cursor":"CUR1","items":[{"id":"1","name":"One","state":"active","group":{"id":"topics","title":"Topics"},"column_values":[{"id":"status","type":"status","text":"Done","column":{"title":"Status"}}]},{"id":"2","name":"Two","state":"active","group":{"id":"topics","title":"Topics"},"column_values":[{"id":"status","type":"status","text":"","column":{"title":"Status"}}]}]}}]}}`
		page2 = `{"data":{"next_items_page":{"cursor":null,"items":[{"id":"3","name":"Three","state":"active","group":{"id":"other","title":"Other"},"column_values":[]}]}}}`

		idsPage1 = `{"data":{"boards":[{"items_page":{"cursor":"CUR1","items":[{"id":"1"},{"id":"2"}]}}]}}`
		idsPage2 = `{"data":{"next_items_page":{"cursor":null,"items":[{"id":"3"}]}}}`

		subPage = `{"data":{"boards":[{"items_page":{"cursor":null,"items":[{"id":"1","name":"One","state":"active","group":{"id":"g","title":"G"},"column_values":[],"subitems":[{"id":"10","name":"Sub","state":"active","group":{"id":"s","title":"S"},"column_values":[]}]}]}}]}}`

		emptyBoard  = `{"data":{"boards":[{"items_page":{"cursor":null,"items":[]}}]}}`
		noBoard     = `{"data":{"boards":[]}}`
		boardID     = "1111111111"
		groupFilter = "topics"
	)

	type wireRequest struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	type serverReply struct {
		status int
		body   string
	}
	ok := func(body string) serverReply { return serverReply{status: 200, body: body} }
	httpErr := func(status int) serverReply { return serverReply{status: status, body: `{}`} }

	run := func(t *testing.T, req *ListItemsReq, replies []serverReply) (*ListItemsRes, []wireRequest, error) {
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

	ids := func(res *ListItemsRes) []string {
		out := []string{}
		for _, it := range res.Items {
			out = append(out, it.ID)
		}
		return out
	}

	t.Run("two pages: all items in order, cursor followed", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID}, []serverReply{ok(page1), ok(page2)})
		require.NoError(t, err)
		require.Equal(t, []string{"1", "2", "3"}, ids(res))
		require.Equal(t, "Done", res.Items[0].ColumnValues[0].Text)
		require.Equal(t, "Status", res.Items[0].ColumnValues[0].Title)
		require.Equal(t, "Other", res.Items[2].GroupTitle)

		require.Len(t, reqs, 2)
		require.Contains(t, reqs[0].Query, "items_page(limit:100)")
		require.Equal(t, boardID, reqs[0].Variables["boardId"])
		require.Contains(t, reqs[1].Query, "next_items_page(limit:100, cursor:$cursor)")
		require.Equal(t, "CUR1", reqs[1].Variables["cursor"])
	})

	t.Run("ids-only: ids returned and column values not requested", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID, IDsOnly: true}, []serverReply{ok(idsPage1), ok(idsPage2)})
		require.NoError(t, err)
		require.Equal(t, []string{"1", "2", "3"}, ids(res))
		for _, it := range res.Items {
			require.Empty(t, it.Name)
			require.Empty(t, it.ColumnValues)
		}

		require.Len(t, reqs, 2)
		for _, got := range reqs {
			require.NotContains(t, got.Query, "column_values")
			require.NotContains(t, got.Query, "name")
			require.Contains(t, got.Query, "items{id}")
		}

		b, err := res.ToJSON()
		require.NoError(t, err)
		require.JSONEq(t, `["1","2","3"]`, string(b))
		require.Equal(t, "1\n2\n3", strings.TrimSpace(res.ToTable().Render()))
	})

	t.Run("group-id: sends a group rule", func(t *testing.T) {
		t.Parallel()

		_, reqs, err := run(t, &ListItemsReq{BoardID: boardID, GroupID: groupFilter}, []serverReply{ok(emptyBoard)})
		require.NoError(t, err)
		require.Len(t, reqs, 1)
		require.Contains(t, reqs[0].Query, "query_params:$queryParams")
		require.Equal(t, map[string]any{
			"rules": []any{map[string]any{
				"column_id":     "group",
				"compare_value": []any{groupFilter},
				"operator":      "any_of",
			}},
		}, reqs[0].Variables["queryParams"])
	})

	t.Run("name: sends a name rule and keeps exact matches only", func(t *testing.T) {
		t.Parallel()

		const nameBody = `{"data":{"boards":[{"items_page":{"cursor":null,"items":[{"id":"1","name":"One"},{"id":"2","name":"one"},{"id":"3","name":"One"}]}}]}}`
		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID, Name: "One", IDsOnly: true}, []serverReply{ok(nameBody)})
		require.NoError(t, err)
		require.Equal(t, []string{"1", "3"}, ids(res))
		require.Contains(t, reqs[0].Query, "items{id,name}")
		require.NotContains(t, reqs[0].Query, "column_values")
		require.Equal(t, map[string]any{
			"rules": []any{map[string]any{
				"column_id":     "name",
				"compare_value": []any{"One"},
				"operator":      "any_of",
			}},
		}, reqs[0].Variables["queryParams"])
	})

	t.Run("no group-id: no query params", func(t *testing.T) {
		t.Parallel()

		_, reqs, err := run(t, &ListItemsReq{BoardID: boardID}, []serverReply{ok(emptyBoard)})
		require.NoError(t, err)
		require.NotContains(t, reqs[0].Query, "queryParams")
		require.NotContains(t, reqs[0].Variables, "queryParams")
	})

	t.Run("empty board: empty list and no error", func(t *testing.T) {
		t.Parallel()

		for _, idsOnly := range []bool{false, true} {
			res, _, err := run(t, &ListItemsReq{BoardID: boardID, IDsOnly: idsOnly}, []serverReply{ok(emptyBoard)})
			require.NoError(t, err)
			require.Empty(t, res.Items)
			b, err := res.ToJSON()
			require.NoError(t, err)
			require.JSONEq(t, `[]`, string(b))
		}
	})

	t.Run("board not found", func(t *testing.T) {
		t.Parallel()

		res, _, err := run(t, &ListItemsReq{BoardID: boardID}, []serverReply{ok(noBoard)})
		require.Nil(t, res)
		require.ErrorIs(t, err, ErrBoardNotFound)
	})

	t.Run("include-subitems: subitems follow their parent", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID, IncludeSubitems: true}, []serverReply{ok(subPage)})
		require.NoError(t, err)
		require.Contains(t, reqs[0].Query, "subitems{")
		require.Equal(t, []string{"1", "10"}, ids(res))
		require.Equal(t, "1", res.Items[1].ParentItemID)
		require.Empty(t, res.Items[0].ParentItemID)
	})

	t.Run("name filter leaves out subitems", func(t *testing.T) {
		t.Parallel()

		res, _, err := run(t, &ListItemsReq{BoardID: boardID, Name: "One", IncludeSubitems: true}, []serverReply{ok(subPage)})
		require.NoError(t, err)
		require.Equal(t, []string{"1"}, ids(res))
	})

	t.Run("subitems not requested by default", func(t *testing.T) {
		t.Parallel()

		_, reqs, err := run(t, &ListItemsReq{BoardID: boardID}, []serverReply{ok(emptyBoard)})
		require.NoError(t, err)
		require.NotContains(t, reqs[0].Query, "subitems")
	})

	t.Run("retry: HTTP 503 then success", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID, retryDelay: time.Millisecond},
			[]serverReply{httpErr(503), ok(emptyBoard)})
		require.NoError(t, err)
		require.Len(t, reqs, 2)
		require.Empty(t, res.Items)
	})

	t.Run("no retry: HTTP 401", func(t *testing.T) {
		t.Parallel()

		res, reqs, err := run(t, &ListItemsReq{BoardID: boardID, retryDelay: time.Millisecond}, []serverReply{httpErr(401)})
		require.Len(t, reqs, 1)
		require.Nil(t, res)
		require.ErrorContains(t, err, "items page query")
	})
}

// TestListItemsRes_ToTable verifies the details table shows one row per item
// with a column per distinct column title, using each column's text.
func TestListItemsRes_ToTable(t *testing.T) {
	t.Parallel()

	res := &ListItemsRes{Items: []ListedItem{
		{ID: "1", Name: "One", GroupTitle: "Topics", State: "active", ColumnValues: []ColumnValue{{Title: "Status", Text: "Done"}}},
		{ID: "2", Name: "Two", GroupTitle: "Other", State: "active", ColumnValues: []ColumnValue{{Title: "Owner", Text: "Ann"}}},
	}}

	out := res.ToTable().Render()
	for _, want := range []string{"ITEM_ID", "STATUS", "OWNER", "One", "Done", "Ann", "Topics"} {
		require.Contains(t, out, want)
	}
}
