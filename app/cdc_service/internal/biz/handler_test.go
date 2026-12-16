package biz

import (
	"context"
	"errors"
	"testing"

	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"chat_server/internal/infra/outbox"
)

type publishedRecord struct {
	key     string
	payload string
	headers []kgo.RecordHeader
}

func TestOutboxEventHandler_OnRow(t *testing.T) {
	fullTable := &schema.Table{
		Schema: "chat_group",
		Name:   "outbox",
		Columns: []schema.TableColumn{
			{Name: "uuid"},
			{Name: "aggregate_id"},
			{Name: "event_type"},
			{Name: "payload"},
		},
	}

	t.Run("publishes rows individually routed by aggregate_id", func(t *testing.T) {
		var sent []publishedRecord
		handler := NewOutboxEventHandler(nil, func(_ context.Context, key, payload []byte, headers []kgo.RecordHeader) error {
			sent = append(sent, publishedRecord{
				key:     string(key),
				payload: string(payload),
				headers: headers,
			})
			return nil
		})

		err := handler.OnRow(&canal.RowsEvent{
			Table:  fullTable,
			Action: canal.InsertAction,
			Rows: [][]any{
				{"O1001", "G1001", "group_created", `{"group_id":"G1001"}`},
				{"O1002", "G1002", "group_joined", `{"group_id":"G1002"}`},
			},
		})
		require.NoError(t, err)
		require.Len(t, sent, 2)

		assert.Equal(t, "G1001", sent[0].key)
		assert.Equal(t, `{"group_id":"G1001"}`, sent[0].payload)
		assert.Equal(t, "group_created", outbox.ExtractEventType(sent[0].headers))
		assert.Equal(t, "O1001", extractHeader(sent[0].headers, "event_id"))

		assert.Equal(t, "G1002", sent[1].key)
		assert.Equal(t, `{"group_id":"G1002"}`, sent[1].payload)
		assert.Equal(t, "group_joined", outbox.ExtractEventType(sent[1].headers))
		assert.Equal(t, "O1002", extractHeader(sent[1].headers, "event_id"))

		assert.True(t, handler.dirty)
	})

	t.Run("missing aggregate_id column in schema fails strictly", func(t *testing.T) {
		calls := 0
		handler := NewOutboxEventHandler(nil, func(_ context.Context, _, _ []byte, _ []kgo.RecordHeader) error {
			calls++
			return nil
		})

		tableWithoutAgg := &schema.Table{
			Schema: "chat_group",
			Name:   "outbox",
			Columns: []schema.TableColumn{
				{Name: "uuid"},
				{Name: "event_type"},
				{Name: "payload"},
			},
		}

		err := handler.OnRow(&canal.RowsEvent{
			Table:  tableWithoutAgg,
			Action: canal.InsertAction,
			Rows: [][]any{
				{"O1234567890", "group_created", `{}`},
			},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing required columns")
		assert.Equal(t, 0, calls)
		assert.False(t, handler.dirty)
	})

	t.Run("publish failure propagates error without marking dirty", func(t *testing.T) {
		pubErr := errors.New("broker timeout")
		handler := NewOutboxEventHandler(nil, func(_ context.Context, _, _ []byte, _ []kgo.RecordHeader) error {
			return pubErr
		})

		err := handler.OnRow(&canal.RowsEvent{
			Table:  fullTable,
			Action: canal.InsertAction,
			Rows: [][]any{
				{"O1001", "G1001", "group_created", `{}`},
			},
		})
		require.ErrorIs(t, err, pubErr)
		assert.False(t, handler.dirty)
	})

	t.Run("ignores non-insert actions, empty rows, and non-outbox tables", func(t *testing.T) {
		calls := 0
		handler := NewOutboxEventHandler(nil, func(_ context.Context, _, _ []byte, _ []kgo.RecordHeader) error {
			calls++
			return nil
		})

		require.NoError(t, handler.OnRow(&canal.RowsEvent{
			Table:  fullTable,
			Action: canal.UpdateAction,
			Rows:   [][]any{{"O123", "G1", "group_created", `{}`}},
		}))
		require.NoError(t, handler.OnRow(&canal.RowsEvent{
			Table:  fullTable,
			Action: canal.InsertAction,
			Rows:   nil,
		}))
		require.NoError(t, handler.OnRow(&canal.RowsEvent{
			Table:  &schema.Table{Schema: "chat_group", Name: "group_info"},
			Action: canal.InsertAction,
			Rows:   [][]any{{"G1"}},
		}))
		assert.Equal(t, 0, calls)
		assert.False(t, handler.dirty)
	})
}

func extractHeader(headers []kgo.RecordHeader, key string) string {
	for _, h := range headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}
