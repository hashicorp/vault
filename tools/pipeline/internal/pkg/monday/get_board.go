// Copyright IBM Corp. 2026
// SPDX-License-Identifier: BUSL-1.1

package monday

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	graphql "github.com/hasura/go-graphql-client"
	"github.com/jedib0t/go-pretty/v6/table"
)

const (
	// statusColumnType is the Monday.com column type that carries labels.
	statusColumnType = "status"
	// subitemsColumnType is the Monday.com column type of a board's subitems
	// column.
	subitemsColumnType = "subtasks"
)

// GetBoardReq is a request to read the details of a Monday.com board. It is
// read-only and reads the board in any state, so archived and deleted boards
// can be inspected.
type GetBoardReq struct {
	// BoardID selects the board to read.
	BoardID string

	// retryDelay overrides the delay between retries. Zero uses defaultRetryDelay.
	retryDelay time.Duration
}

// BoardColumn is one column of a board. Labels is only set for a status
// column and holds the label texts in Monday.com's index order. Labels are
// matched case-sensitively by commands that set a status.
type BoardColumn struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Type   string   `json:"type"`
	Labels []string `json:"labels,omitempty"`
}

// GetBoardRes describes the board that was read. WorkspaceID is empty and
// WorkspaceName is MainWorkspaceName for a board in the Main workspace.
// SubitemBoardID is empty when the board has no subitems column.
type GetBoardRes struct {
	BoardID        string        `json:"board_id"`
	Name           string        `json:"name"`
	State          string        `json:"state"`
	BoardKind      string        `json:"board_kind"`
	WorkspaceID    string        `json:"workspace_id"`
	WorkspaceName  string        `json:"workspace_name"`
	ItemsCount     int           `json:"items_count"`
	Columns        []BoardColumn `json:"columns"`
	SubitemBoardID string        `json:"subitem_board_id"`
	UpdatedAt      string        `json:"updated_at"`
}

// Run reads the board. A board that does not exist returns ErrBoardNotFound.
//
// Retryable errors are retried for up to 5 attempts.
func (r *GetBoardReq) Run(ctx context.Context, client *graphql.Client) (*GetBoardRes, error) {
	slog.Default().DebugContext(ctx, "Getting Monday board",
		slog.String("board_id", r.BoardID),
	)

	b, err := getBoard(ctx, client, r.BoardID, r.retryDelay)
	if err != nil {
		return nil, err
	}

	res := &GetBoardRes{
		BoardID:       b.ID,
		Name:          b.Name,
		State:         b.State,
		BoardKind:     b.BoardKind,
		WorkspaceID:   b.WorkspaceID,
		WorkspaceName: b.WorkspaceName,
		ItemsCount:    b.ItemsCount,
		Columns:       make([]BoardColumn, 0, len(b.Columns)),
		UpdatedAt:     b.UpdatedAt,
	}

	for _, c := range b.Columns {
		col := BoardColumn{ID: c.ID, Title: c.Title, Type: c.Type}

		switch c.Type {
		case statusColumnType:
			col.Labels = parseStatusLabels(c.SettingsStr)
		case subitemsColumnType:
			if res.SubitemBoardID == "" {
				res.SubitemBoardID = parseSubitemBoardID(c.SettingsStr)
			}
		}

		res.Columns = append(res.Columns, col)
	}

	return res, nil
}

// parseStatusLabels returns the label texts from a status column's
// settings_str, ordered by label index. The shape of settings_str differs per
// column type and between accounts, so anything that does not parse as a
// labels object or array yields no labels instead of an error. Labels with an
// empty text are skipped.
func parseStatusLabels(settingsStr string) []string {
	var settings struct {
		Labels json.RawMessage `json:"labels"`
	}
	if err := json.Unmarshal([]byte(settingsStr), &settings); err != nil || len(settings.Labels) == 0 {
		return nil
	}

	// The usual shape is an object keyed by label index: {"0":"Working on it"}.
	var byIndex map[string]string
	if err := json.Unmarshal(settings.Labels, &byIndex); err == nil {
		keys := make([]string, 0, len(byIndex))
		for k, v := range byIndex {
			if v != "" {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool {
			a, errA := strconv.Atoi(keys[i])
			b, errB := strconv.Atoi(keys[j])
			if errA == nil && errB == nil {
				return a < b
			}
			return keys[i] < keys[j]
		})

		labels := make([]string, 0, len(keys))
		for _, k := range keys {
			labels = append(labels, byIndex[k])
		}
		return labels
	}

	// Some column configurations return a plain array of label texts.
	var list []string
	if err := json.Unmarshal(settings.Labels, &list); err == nil {
		labels := make([]string, 0, len(list))
		for _, l := range list {
			if l != "" {
				labels = append(labels, l)
			}
		}
		return labels
	}

	return nil
}

// parseSubitemBoardID returns the first board id in a subitems column's
// settings_str {"boardIds":[123]}, or "" when it is missing or malformed.
// Monday.com sends the ids as numbers, but strings are accepted too.
func parseSubitemBoardID(settingsStr string) string {
	var settings struct {
		BoardIDs []json.RawMessage `json:"boardIds"`
	}
	if err := json.Unmarshal([]byte(settingsStr), &settings); err != nil || len(settings.BoardIDs) == 0 {
		return ""
	}

	var s string
	if err := json.Unmarshal(settings.BoardIDs[0], &s); err == nil {
		return s
	}

	var n json.Number
	if err := json.Unmarshal(settings.BoardIDs[0], &n); err == nil {
		return n.String()
	}

	return ""
}

// ToJSON marshals the response to JSON.
func (r *GetBoardRes) ToJSON() ([]byte, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("marshaling get board response to JSON: %w", err)
	}
	return b, nil
}

// ToTable marshals the response to a text table of field and value rows. Each
// column is a row, and a status column lists its quoted labels.
func (r *GetBoardRes) ToTable() table.Writer {
	t := table.NewWriter()
	t.Style().Options.DrawBorder = false
	t.Style().Options.SeparateColumns = false
	t.Style().Options.SeparateFooter = false
	t.Style().Options.SeparateHeader = false
	t.Style().Options.SeparateRows = false
	t.AppendHeader(table.Row{"field", "value"})
	t.AppendRow(table.Row{"board_id", r.BoardID})
	t.AppendRow(table.Row{"name", r.Name})
	t.AppendRow(table.Row{"state", r.State})
	t.AppendRow(table.Row{"board_kind", r.BoardKind})
	t.AppendRow(table.Row{"workspace_id", r.WorkspaceID})
	t.AppendRow(table.Row{"workspace_name", r.WorkspaceName})
	t.AppendRow(table.Row{"items_count", strconv.Itoa(r.ItemsCount)})
	t.AppendRow(table.Row{"subitem_board_id", r.SubitemBoardID})
	t.AppendRow(table.Row{"updated_at", r.UpdatedAt})
	for _, c := range r.Columns {
		value := fmt.Sprintf("%s (%s)", c.Title, c.Type)
		if len(c.Labels) > 0 {
			quoted := make([]string, 0, len(c.Labels))
			for _, l := range c.Labels {
				quoted = append(quoted, strconv.Quote(l))
			}
			value += " labels: " + strings.Join(quoted, ", ")
		}
		t.AppendRow(table.Row{"column " + c.ID, value})
	}
	return t
}
