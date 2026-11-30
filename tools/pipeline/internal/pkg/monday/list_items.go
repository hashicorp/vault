// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/avast/retry-go/v4"
	graphql "github.com/hasura/go-graphql-client"
	"github.com/jedib0t/go-pretty/v6/table"
)

// listItemsPageLimit is the largest page size the Monday.com items_page API allows.
const listItemsPageLimit = 100

// ListItemsReq is a request to list the items on a Monday.com board. It is
// read-only. A subitem lives on its own subitem board, so pass that board's id
// as BoardID to list subitems directly.
type ListItemsReq struct {
	// BoardID is the board to list.
	BoardID string
	// GroupID limits the list to one group when set.
	GroupID string
	// Name limits the list to items whose name equals Name exactly. The server
	// narrows by name and the client keeps only exact matches.
	Name string
	// IDsOnly requests only the item ids from the API.
	IDsOnly bool
	// IncludeSubitems also lists the subitems of each item, after their parent.
	IncludeSubitems bool

	// retryDelay overrides the delay between retries. Zero uses defaultRetryDelay.
	retryDelay time.Duration
	// firstOnly stops paging once an item has been listed.
	firstOnly bool
}

// ListedItem is one item in a ListItemsRes. In ids-only mode only ID is set.
type ListedItem struct {
	ID           string        `json:"item_id"`
	Name         string        `json:"item_name"`
	GroupID      string        `json:"group_id"`
	GroupTitle   string        `json:"group_title"`
	State        string        `json:"state"`
	ParentItemID string        `json:"parent_item_id,omitempty"`
	ColumnValues []ColumnValue `json:"column_values"`
}

// ListItemsRes holds the listed items in the order the API returned them.
type ListItemsRes struct {
	IDsOnly bool
	Items   []ListedItem
}

// listNode is one item node of an items page. The node type decides which
// fields are sent to the API, so ids-only requests never ask for column values.
type listNode interface {
	listed() ListedItem
	// subitems returns the item's subitems, or nil when none were requested.
	subitems() []ListedItem
}

// idNode selects only the item id.
type idNode struct {
	ID string `graphql:"id"`
}

func (n idNode) listed() ListedItem     { return ListedItem{ID: n.ID} }
func (n idNode) subitems() []ListedItem { return nil }

// idNameNode selects the id and name, which a name filter needs to keep exact
// matches only.
type idNameNode struct {
	ID   string `graphql:"id"`
	Name string `graphql:"name"`
}

func (n idNameNode) listed() ListedItem     { return ListedItem{ID: n.ID, Name: n.Name} }
func (n idNameNode) subitems() []ListedItem { return nil }

// fullNode selects the details of an item, including its column values.
type fullNode struct {
	ID    string `graphql:"id"`
	Name  string `graphql:"name"`
	State string `graphql:"state"`
	Group struct {
		ID    string `graphql:"id"`
		Title string `graphql:"title"`
	} `graphql:"group"`
	ColumnValues []struct {
		ID     string `graphql:"id"`
		Type   string `graphql:"type"`
		Text   string `graphql:"text"`
		Column struct {
			Title string `graphql:"title"`
		} `graphql:"column"`
	} `graphql:"column_values"`
}

func (n fullNode) listed() ListedItem {
	li := ListedItem{
		ID:           n.ID,
		Name:         n.Name,
		GroupID:      n.Group.ID,
		GroupTitle:   n.Group.Title,
		State:        n.State,
		ColumnValues: make([]ColumnValue, 0, len(n.ColumnValues)),
	}
	for _, cv := range n.ColumnValues {
		li.ColumnValues = append(li.ColumnValues, ColumnValue{ID: cv.ID, Title: cv.Column.Title, Type: cv.Type, Text: cv.Text})
	}
	return li
}
func (n fullNode) subitems() []ListedItem { return nil }

// The *SubNode types add the subitems of each item to the selection.
type idSubNode struct {
	idNode
	Subitems []idNode `graphql:"subitems"`
}

type idNameSubNode struct {
	idNameNode
	Subitems []idNameNode `graphql:"subitems"`
}

type fullSubNode struct {
	fullNode
	Subitems []fullNode `graphql:"subitems"`
}

func (n idSubNode) subitems() []ListedItem     { return listedAll(n.Subitems, n.ID) }
func (n idNameSubNode) subitems() []ListedItem { return listedAll(n.Subitems, n.ID) }
func (n fullSubNode) subitems() []ListedItem   { return listedAll(n.Subitems, n.ID) }

func listedAll[N listNode](nodes []N, parentID string) []ListedItem {
	out := make([]ListedItem, 0, len(nodes))
	for _, n := range nodes {
		li := n.listed()
		li.ParentItemID = parentID
		out = append(out, li)
	}
	return out
}

// Run lists every item on the board, following the API cursor until it is
// exhausted. A missing board returns ErrBoardNotFound. An empty board returns
// an empty list. Every page is fetched in one run because the cursor expires
// after about 60 minutes. Each page request retries retryable errors for up to
// 5 attempts.
func (r *ListItemsReq) Run(ctx context.Context, client *graphql.Client) (*ListItemsRes, error) {
	slog.Default().DebugContext(ctx, "Listing Monday board items",
		slog.String("board_id", r.BoardID),
		slog.String("group_id", r.GroupID),
		slog.String("name", r.Name),
		slog.Bool("ids_only", r.IDsOnly),
		slog.Bool("include_subitems", r.IncludeSubitems),
	)

	var (
		items []ListedItem
		err   error
	)
	switch {
	case r.IDsOnly && r.Name == "" && r.IncludeSubitems:
		items, err = listItems[idSubNode](ctx, client, r)
	case r.IDsOnly && r.Name == "":
		items, err = listItems[idNode](ctx, client, r)
	case r.IDsOnly && r.IncludeSubitems:
		items, err = listItems[idNameSubNode](ctx, client, r)
	case r.IDsOnly:
		items, err = listItems[idNameNode](ctx, client, r)
	case r.IncludeSubitems:
		items, err = listItems[fullSubNode](ctx, client, r)
	default:
		items, err = listItems[fullNode](ctx, client, r)
	}
	if err != nil {
		return nil, err
	}

	return &ListItemsRes{IDsOnly: r.IDsOnly, Items: items}, nil
}

// listItems reads every page of items as node type N and flattens each item
// followed by its subitems. The result is never nil.
func listItems[N listNode](ctx context.Context, client *graphql.Client, r *ListItemsReq) ([]ListedItem, error) {
	var rules []ItemsQueryRule
	if r.GroupID != "" {
		rules = append(rules, ItemsQueryRule{ColumnID: "group", CompareValue: []string{r.GroupID}, Operator: "any_of"})
	}
	if r.Name != "" {
		rules = append(rules, ItemsQueryRule{ColumnID: "name", CompareValue: []string{r.Name}, Operator: "any_of"})
	}

	vars := map[string]any{"boardId": graphql.ID(r.BoardID)}

	var (
		cursor *string
		nodes  []N
	)
	if len(rules) > 0 {
		vars["queryParams"] = ItemsQuery{Rules: rules}

		var query struct {
			Boards []struct {
				ItemsPage struct {
					Cursor *string
					Items  []N
				} `graphql:"items_page(limit:100, query_params:$queryParams)"`
			} `graphql:"boards(ids:[$boardId])"`
		}
		if err := r.query(ctx, client, &query, vars); err != nil {
			return nil, err
		}
		if len(query.Boards) == 0 {
			return nil, fmt.Errorf("%w: board %s", ErrBoardNotFound, r.BoardID)
		}
		cursor, nodes = query.Boards[0].ItemsPage.Cursor, query.Boards[0].ItemsPage.Items
	} else {
		var query struct {
			Boards []struct {
				ItemsPage struct {
					Cursor *string
					Items  []N
				} `graphql:"items_page(limit:100)"`
			} `graphql:"boards(ids:[$boardId])"`
		}
		if err := r.query(ctx, client, &query, vars); err != nil {
			return nil, err
		}
		if len(query.Boards) == 0 {
			return nil, fmt.Errorf("%w: board %s", ErrBoardNotFound, r.BoardID)
		}
		cursor, nodes = query.Boards[0].ItemsPage.Cursor, query.Boards[0].ItemsPage.Items
	}

	items := []ListedItem{}
	items = appendNodes(items, nodes, r.Name)

	for cursor != nil && *cursor != "" && !(r.firstOnly && len(items) > 0) {
		var next struct {
			NextItemsPage struct {
				Cursor *string
				Items  []N
			} `graphql:"next_items_page(limit:100, cursor:$cursor)"`
		}
		if err := r.query(ctx, client, &next, map[string]any{"cursor": graphql.String(*cursor)}); err != nil {
			return nil, err
		}
		cursor = next.NextItemsPage.Cursor
		items = appendNodes(items, next.NextItemsPage.Items, r.Name)
	}

	return items, nil
}

// appendNodes adds each node to items, followed by its subitems. With a name
// filter it keeps only the nodes whose name is an exact match and leaves out
// their subitems.
func appendNodes[N listNode](items []ListedItem, nodes []N, name string) []ListedItem {
	for _, n := range nodes {
		li := n.listed()
		if name != "" && li.Name != name {
			continue
		}
		items = append(items, li)
		if name == "" {
			items = append(items, n.subitems()...)
		}
	}
	return items
}

// query runs one items page query, retrying retryable errors.
func (r *ListItemsReq) query(ctx context.Context, client *graphql.Client, q any, vars map[string]any) error {
	err := retry.Do(
		func() error {
			if err := client.Query(ctx, q, vars); err != nil {
				slog.Default().DebugContext(ctx, "items page query failed",
					slog.String("error", err.Error()),
				)
				return err
			}
			return nil
		},
		retry.Attempts(5),
		retry.Delay(retryDelayOrDefault(r.retryDelay)),
		retry.DelayType(retry.FixedDelay),
		retry.Context(ctx),
		retry.RetryIf(isRetryableError),
		retry.WrapContextErrorWithLastError(true),
	)
	if err != nil {
		return fmt.Errorf("items page query: %w", err)
	}
	return nil
}

// ToJSON marshals the response to JSON. ids-only is an array of id strings,
// and details is an array of item objects with each column's id, title, type
// and text. An empty list is [].
func (r *ListItemsRes) ToJSON() ([]byte, error) {
	var v any = r.Items
	if r.IDsOnly {
		ids := make([]string, 0, len(r.Items))
		for _, it := range r.Items {
			ids = append(ids, it.ID)
		}
		v = ids
	}

	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshaling list items response to JSON: %w", err)
	}
	return b, nil
}

// ToTable renders the response as a text table. ids-only is one id per line
// with no header. Details has one row per item and one column per distinct
// column title, in first-seen order, showing each column's text.
func (r *ListItemsRes) ToTable() table.Writer {
	t := table.NewWriter()
	t.Style().Options.DrawBorder = false
	t.Style().Options.SeparateColumns = false
	t.Style().Options.SeparateFooter = false
	t.Style().Options.SeparateHeader = false
	t.Style().Options.SeparateRows = false

	if r.IDsOnly {
		// No padding, so each line is exactly the id for scripts.
		t.Style().Box.PaddingLeft = ""
		t.Style().Box.PaddingRight = ""
		for _, it := range r.Items {
			t.AppendRow(table.Row{it.ID})
		}
		return t
	}

	var titles []string
	seen := map[string]bool{}
	for _, it := range r.Items {
		for _, cv := range it.ColumnValues {
			if !seen[cv.Title] {
				seen[cv.Title] = true
				titles = append(titles, cv.Title)
			}
		}
	}

	header := table.Row{"item_id", "name", "group", "state"}
	for _, title := range titles {
		header = append(header, title)
	}
	t.AppendHeader(header)

	for _, it := range r.Items {
		row := table.Row{it.ID, it.Name, it.GroupTitle, it.State}
		texts := map[string]string{}
		for _, cv := range it.ColumnValues {
			texts[cv.Title] = cv.Text
		}
		for _, title := range titles {
			row = append(row, texts[title])
		}
		t.AppendRow(row)
	}
	return t
}
