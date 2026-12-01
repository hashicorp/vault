// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/jedib0t/go-pretty/v6/table"
)

type GetItemIDReq struct {
	BoardID  string
	ItemName string
	ParentID string
	// Unique makes a board lookup fail when more than one item has the exact
	// name, listing the ids, instead of returning the first match. It reads
	// every page of candidates. It does not apply to a parent-id lookup.
	Unique bool

	// retryDelay overrides the delay between retries. Zero uses defaultRetryDelay.
	retryDelay time.Duration
}

// GetItemIDRes holds the located item ID and the ID of the board it lives on.
// For a regular item lookup, BoardID echoes the request's BoardID,
// but for a subitem lookup BoardID echoes the subitem board ID.
type GetItemIDRes struct {
	ItemID  string `json:"item_id"`
	BoardID string `json:"board_id"`
}

// ItemsQuery mirrors Monday's ItemsQuery input type
type ItemsQuery struct {
	Rules []ItemsQueryRule `json:"rules"`
}

// ItemsQueryRule mirrors Monday's ItemsQueryRule input type. It filters
// the ColumnID's against CompareValue to satisfy the Operator.
type ItemsQueryRule struct {
	ColumnID     string   `json:"column_id"`
	CompareValue []string `json:"compare_value"`
	Operator     string   `json:"operator"`
}

func (r *GetItemIDReq) Run(ctx context.Context, client *graphql.Client) (*GetItemIDRes, error) {
	slog.Default().DebugContext(ctx, "Getting Monday board item_id",
		slog.String("board_id", r.BoardID),
		slog.String("item_name", r.ItemName),
		slog.String("parent_id", r.ParentID),
	)

	if r.ParentID != "" {
		return r.getByParent(ctx, client)
	}

	return r.getByBoard(ctx, client)
}

// getByBoard returns the first item on the board whose name matches ItemName exactly.
// It lists the board's items with ItemName as the filter. It stops at the first
// match, or with Unique reads every page so duplicate names are visible. The
// result's BoardID is the requested BoardID.
func (r *GetItemIDReq) getByBoard(ctx context.Context, client *graphql.Client) (*GetItemIDRes, error) {
	list, err := (&ListItemsReq{BoardID: r.BoardID, Name: r.ItemName, IDsOnly: true, firstOnly: !r.Unique, retryDelay: r.retryDelay}).Run(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("querying item by item-name: %w", err)
	}

	if len(list.Items) == 0 {
		return nil, fmt.Errorf("couldn't find id for item %s", r.ItemName)
	}

	if r.Unique && len(list.Items) > 1 {
		ids := make([]string, 0, len(list.Items))
		for _, it := range list.Items {
			ids = append(ids, it.ID)
		}
		return nil, fmt.Errorf("%d items are named %q on board %s, ids: %s",
			len(ids), r.ItemName, r.BoardID, strings.Join(ids, ", "))
	}

	slog.Default().DebugContext(ctx, "item ID located", slog.String("item_id", list.Items[0].ID))
	return &GetItemIDRes{ItemID: list.Items[0].ID, BoardID: r.BoardID}, nil
}

// getByParent returns the first subitem under the parent item whose name
// matches ItemName exactly (copy names from the template to make sure whitespace matches).
// The result's BoardID is the ID of the subitem board.
func (r *GetItemIDReq) getByParent(ctx context.Context, client *graphql.Client) (*GetItemIDRes, error) {
	var query struct {
		Items []struct {
			Subitems []struct {
				ID    graphql.ID `graphql:"id"`
				Name  string     `graphql:"name"`
				Board struct {
					ID graphql.ID `graphql:"id"`
				} `graphql:"board"`
			} `graphql:"subitems"`
		} `graphql:"items(ids:[$parentId])"`
	}

	vars := map[string]any{
		"parentId": graphql.ID(r.ParentID),
	}

	err := doWithRetry(ctx, idempotentPolicy, r.retryDelay, func() error {
		return client.Query(ctx, &query, vars)
	})
	if err != nil {
		return nil, fmt.Errorf("querying subitem by parent-id: %w", err)
	}

	if len(query.Items) < 1 {
		return nil, fmt.Errorf("parent item %s not found", r.ParentID)
	}

	for _, sub := range query.Items[0].Subitems {
		if sub.Name == r.ItemName {
			slog.Default().DebugContext(ctx, "subitem ID located", slog.String("item_id", string(sub.ID)),
				slog.String("board_id", string(sub.Board.ID)))
			return &GetItemIDRes{ItemID: string(sub.ID), BoardID: string(sub.Board.ID)}, nil
		}
	}

	return nil, fmt.Errorf("couldn't find subitem %s under parent item %s", r.ItemName, r.ParentID)
}

// marshal the response data to JSON
func (r *GetItemIDRes) ToJSON() ([]byte, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("marshalling response to JSON: %w", err)
	}

	return b, nil
}

func (r *GetItemIDRes) ToTable() table.Writer {
	t := table.NewWriter()
	t.Style().Options.DrawBorder = false
	t.Style().Options.SeparateColumns = false
	t.Style().Options.SeparateFooter = false
	t.Style().Options.SeparateHeader = false
	t.Style().Options.SeparateRows = false
	t.AppendHeader(table.Row{"item_id", "board_id"})
	t.AppendRow(table.Row{r.ItemID, r.BoardID})
	return t
}
