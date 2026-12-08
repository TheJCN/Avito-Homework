package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJCN/Avito-Course/internal/consumer/tripcommands"
	"github.com/TheJCN/Avito-Course/internal/domain/trip"
)

func TestCompletedRecord(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("test", 3*3600))
	value := trip.New(uuid.New(), uuid.New(), 0, 0, 1, 1, 100, at)
	if err := value.Finish(at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	record, err := completedRecord("events", value, at.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var event completedEvent
	if err := json.Unmarshal(record.Value, &event); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{}
	for _, h := range record.Headers {
		headers[h.Key] = string(h.Value)
	}
	if record.Topic != "events" || string(record.Key) != value.ID().String() || event.TripID != value.ID() ||
		event.Price != 100 || event.ID == uuid.Nil || event.DriverID != value.DriverID() || event.UserID != value.UserID() {
		t.Fatalf("unexpected event: %+v", event)
	}
	if headers["event_type"] != "trip.completed" || event.Type != "trip.completed" ||
		headers["event_id"] != event.ID.String() || headers["content-type"] != "application/json" || event.StartedAt.Location() != time.UTC ||
		!event.FinishedAt.Equal(at.Add(time.Hour)) || !event.OccurredAt.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("incorrect headers or timestamps: %v %+v", headers, event)
	}
}

type commandFn func(context.Context, []byte, []byte) (string, error)

func (f commandFn) Handle(ctx context.Context, key, value []byte) (string, error) {
	return f(ctx, key, value)
}

type commitSpy struct{ offsets []int64 }

func (s *commitSpy) CommitRecords(_ context.Context, records ...*kgo.Record) error {
	for _, r := range records {
		s.offsets = append(s.offsets, r.Offset)
	}
	return nil
}

func TestDLQFailureDoesNotCommitPastFailedRecord(t *testing.T) {
	t.Parallel()
	const brokenBody = "broken"
	const commandTopic = "commands"
	cfg := Settings{Brokers: []string{"127.0.0.1:9092"}, DLQ: "dead", Timeout: time.Second}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p, err := NewProducer(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	broken := errors.New("broker unavailable")
	var dlqRecord *kgo.Record
	p.send = func(_ context.Context, r *kgo.Record) error { dlqRecord = r; return broken }
	var seen []string
	handler := commandFn(func(_ context.Context, _, body []byte) (string, error) {
		seen = append(seen, string(body))
		if string(body) == brokenBody {
			return "", tripcommands.ErrInvalidJSON
		}
		return "ok", nil
	})
	c, err := NewConsumer(cfg, handler, p, logger)
	if err != nil {
		t.Fatal(err)
	}
	records := []*kgo.Record{
		{Topic: commandTopic, Partition: 3, Offset: 10, Value: []byte("ok")},
		{Topic: commandTopic, Partition: 3, Offset: 11, Key: []byte("driver"), Value: []byte(brokenBody)},
		{Topic: commandTopic, Partition: 3, Offset: 12, Value: []byte("next")},
	}
	fetches := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: commandTopic, Partitions: []kgo.FetchPartition{{Partition: 3, Records: records}}}}}}
	ctx := context.Background()
	committer := &commitSpy{}
	if err := c.process(ctx, ctx, committer, fetches); !errors.Is(err, broken) {
		t.Fatalf("expected failure: %v", err)
	}
	if !reflect.DeepEqual(seen, []string{"ok", brokenBody}) || !reflect.DeepEqual(committer.offsets, []int64{10}) {
		t.Fatalf("processed %v, committed %v", seen, committer.offsets)
	}
	if dlqRecord == nil || dlqRecord.Topic != "dead" || string(dlqRecord.Value) != brokenBody || string(dlqRecord.Key) != "driver" {
		t.Fatal("DLQ did not preserve original record")
	}
	fields := map[string]string{}
	for _, h := range dlqRecord.Headers {
		fields[h.Key] = string(h.Value)
	}
	if fields["dlq.original_offset"] != "11" || fields["dlq.original_partition"] != "3" || fields["dlq.original_topic"] != commandTopic ||
		fields["dlq.reason"] != "invalid_json" || fields["dlq.error"] == "" || fields["dlq.occurred_at"] == "" {
		t.Fatalf("bad DLQ metadata: %v", fields)
	}
}
