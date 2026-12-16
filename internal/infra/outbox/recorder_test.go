package outbox

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordOutboxEvent_Validation(t *testing.T) {
	err := RecordOutboxEvent(context.Background(), nil, "   ", "group_created", []byte(`{}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "aggregate_id")

	err = RecordOutboxEvent(context.Background(), nil, "G1001", "  ", []byte(`{}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "event_type")
}
