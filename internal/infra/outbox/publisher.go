package outbox

import (
	"github.com/twmb/franz-go/pkg/kgo"
)

const EventTypeHeader = "event_type"

func ExtractEventType(headers []kgo.RecordHeader) string {
	for _, h := range headers {
		if h.Key == EventTypeHeader {
			return string(h.Value)
		}
	}
	return ""
}
