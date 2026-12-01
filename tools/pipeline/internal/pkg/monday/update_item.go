// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/jedib0t/go-pretty/v6/table"
)

type UpdateItemReq struct {
	BoardID  string
	ItemID   string
	ColumnID string
	Value    string
	// ColumnValues is a JSON object keyed by column id, sent through
	// change_multiple_column_values. Mutually exclusive with ColumnID and Value.
	ColumnValues string

	// retryDelay overrides the delay between retries. Zero uses defaultRetryDelay.
	retryDelay time.Duration
}

type UpdateItemRes struct {
	ItemID   string `json:"item_id"`
	ItemName string `json:"item_name"`
	NewValue string `json:"new_value"`
}

func (r *UpdateItemReq) Run(ctx context.Context, client *graphql.Client) (*UpdateItemRes, error) {
	if r.ColumnValues == "" {
		return r.runSimple(ctx, client)
	}

	// Validate before any request is sent.
	if r.ColumnID != "" || r.Value != "" {
		return nil, errors.New("column values cannot be combined with a column id or value")
	}
	var cols map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.ColumnValues), &cols); err != nil {
		return nil, fmt.Errorf("column values must be a JSON object: %w", err)
	}
	if len(cols) == 0 {
		return nil, errors.New("column values must contain at least one column")
	}

	return r.runMultiple(ctx, client)
}

// runSimple sets a single column to a simple string value with
// change_simple_column_value.
func (r *UpdateItemReq) runSimple(ctx context.Context, client *graphql.Client) (*UpdateItemRes, error) {
	slog.Default().DebugContext(ctx, "Updating Monday board column",
		slog.String("board_id", r.BoardID),
		slog.String("item_id", r.ItemID),
		slog.String("column_id", r.ColumnID),
		slog.String("value", r.Value),
	)

	var mutation struct {
		ChangeSimpleColumnValue struct {
			ID   graphql.ID `graphql:"id"`
			Name string     `graphql:"name"`
		} `graphql:"change_simple_column_value(board_id: $boardId, item_id: $itemId, column_id: $columnId, value: $value)"`
	}

	vars := map[string]any{
		"boardId":  graphql.ID(r.BoardID),
		"itemId":   graphql.ID(r.ItemID),
		"columnId": graphql.String(r.ColumnID),
		"value":    graphql.String(r.Value),
	}

	var res *UpdateItemRes
	err := doWithRetry(ctx, idempotentPolicy, r.retryDelay,
		func() error {
			if err := client.Mutate(ctx, &mutation, vars); err != nil {
				slog.Default().DebugContext(ctx, "change_simple_column_value mutation failed",
					slog.String("error", err.Error()),
				)
				return err
			}
			res = &UpdateItemRes{
				ItemID:   fmt.Sprintf("%v", mutation.ChangeSimpleColumnValue.ID),
				ItemName: mutation.ChangeSimpleColumnValue.Name,
				NewValue: r.Value,
			}
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("change_simple_column_value mutation: %w", err)
	}

	slog.Default().DebugContext(ctx, "Simple column value updated",
		slog.String("item_id", res.ItemID),
		slog.String("item_name", res.ItemName),
		slog.String("value", res.NewValue),
	)

	return res, nil
}

// runMultiple sets one or more columns, of any type, with
// change_multiple_column_values. Setting column values is idempotent, so the
// general isRetryableError policy applies.
func (r *UpdateItemReq) runMultiple(ctx context.Context, client *graphql.Client) (*UpdateItemRes, error) {
	slog.Default().DebugContext(ctx, "Updating Monday board columns",
		slog.String("board_id", r.BoardID),
		slog.String("item_id", r.ItemID),
		slog.String("column_values", r.ColumnValues),
	)

	var mutation struct {
		ChangeMultipleColumnValues struct {
			ID   graphql.ID `graphql:"id"`
			Name string     `graphql:"name"`
		} `graphql:"change_multiple_column_values(board_id: $boardId, item_id: $itemId, column_values: $columnValues)"`
	}

	vars := map[string]any{
		"boardId":      graphql.ID(r.BoardID),
		"itemId":       graphql.ID(r.ItemID),
		"columnValues": columnValuesJSON(r.ColumnValues),
	}

	var res *UpdateItemRes
	err := doWithRetry(ctx, idempotentPolicy, r.retryDelay,
		func() error {
			if err := client.Mutate(ctx, &mutation, vars); err != nil {
				slog.Default().DebugContext(ctx, "change_multiple_column_values mutation failed",
					slog.String("error", err.Error()),
				)
				return err
			}
			res = &UpdateItemRes{
				ItemID:   fmt.Sprintf("%v", mutation.ChangeMultipleColumnValues.ID),
				ItemName: mutation.ChangeMultipleColumnValues.Name,
				NewValue: r.ColumnValues,
			}
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("change_multiple_column_values mutation: %w", err)
	}

	slog.Default().DebugContext(ctx, "Column values updated",
		slog.String("item_id", res.ItemID),
		slog.String("item_name", res.ItemName),
	)

	return res, nil
}

// marshal the response data to JSON
func (r *UpdateItemRes) ToJSON() ([]byte, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("marshalling response to JSON: %w", err)
	}

	return b, nil
}

// output response to table
func (r *UpdateItemRes) ToTable() table.Writer {
	t := table.NewWriter()
	t.Style().Options.DrawBorder = false
	t.Style().Options.SeparateColumns = false
	t.Style().Options.SeparateFooter = false
	t.Style().Options.SeparateHeader = false
	t.Style().Options.SeparateRows = false
	t.AppendHeader(table.Row{"item_id", "item_name", "new_value"})
	t.AppendRow(table.Row{r.ItemID, r.ItemName, r.NewValue})
	return t
}
