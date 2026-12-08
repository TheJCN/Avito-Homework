package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/TheJCN/Avito-Course/internal/consumer/tripcommands"
)

const (
	maxPollRecords      = 8
	maxPartitionWorkers = 4
)

type commandHandler interface {
	Handle(context.Context, []byte, []byte) (string, error)
}

type Consumer struct {
	cfg      Settings
	handle   commandHandler
	producer *Producer
	logger   *slog.Logger
	consumed metric.Int64Counter
	lag      metric.Int64Gauge
}

func NewConsumer(cfg Settings, h commandHandler, p *Producer, logger *slog.Logger) (*Consumer, error) {
	meter := otel.Meter("trip-service/kafka")
	count, err := meter.Int64Counter("tripgo.commands.consumed")
	if err != nil {
		return nil, err
	}
	lag, err := meter.Int64Gauge("tripgo.consumer.lag")
	if err != nil {
		return nil, err
	}
	return &Consumer{cfg: cfg, handle: h, producer: p, logger: logger, consumed: count, lag: lag}, nil
}

// Run stops fetching immediately on stop, while work remains alive to finish
// and commit the current records within the application's shutdown budget.
func (c *Consumer) Run(stop, work context.Context) {
	for stop.Err() == nil {
		err := c.session(stop, work)
		if stop.Err() != nil {
			return
		}
		c.logger.WarnContext(work, "Kafka consumer session interrupted; rejoining", "error", err)
		backoff := time.NewTimer(time.Second)
		select {
		case <-stop.Done():
			backoff.Stop()
			return
		case <-backoff.C:
		}
	}
}

func (c *Consumer) session(stop, work context.Context) error {
	client, err := kgo.NewClient(kgo.SeedBrokers(c.cfg.Brokers...), kgo.DialTimeout(c.cfg.Timeout),
		kgo.RequestTimeoutOverhead(c.cfg.Timeout), kgo.ConsumeTopics(c.cfg.Commands),
		kgo.ConsumerGroup(c.cfg.Group), kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(),
		kgo.RebalanceTimeout(2*time.Minute), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		return err
	}
	defer func() {
		client.AllowRebalance()
		ctx, cancel := context.WithTimeout(work, c.cfg.Timeout)
		defer cancel()
		_ = client.LeaveGroupContext(ctx)
		client.Close()
	}()
	for stop.Err() == nil {
		fetches := client.PollRecords(stop, maxPollRecords)
		err = c.process(stop, work, client, fetches)
		client.AllowRebalance()
		if err != nil {
			return err
		}
		if stop.Err() == nil && fetches.Err() != nil {
			return fetches.Err()
		}
	}
	return nil
}

type committer interface {
	CommitRecords(context.Context, ...*kgo.Record) error
}

func (c *Consumer) process(stop, work context.Context, client committer, fetches kgo.Fetches) error {
	// A consumer session subscribes to exactly one command topic.
	index := make(map[int32]int)
	partitions := make([][]*kgo.Record, 0, maxPollRecords)
	fetches.EachPartition(func(p kgo.FetchTopicPartition) {
		if len(p.Records) == 0 {
			return
		}
		key := p.Partition
		i, exists := index[key]
		if !exists {
			i = len(partitions)
			index[key] = i
			partitions = append(partitions, nil)
		}
		partitions[i] = append(partitions[i], p.Records...)
	})
	completed := make([]*kgo.Record, len(partitions))
	var group errgroup.Group
	group.SetLimit(maxPartitionWorkers)
	for i, records := range partitions {
		group.Go(func() error {
			for _, record := range records {
				if stop.Err() != nil || work.Err() != nil {
					break
				}
				if err := c.consume(work, record); err != nil {
					return err
				}
				completed[i] = record
			}
			return nil
		})
	}
	batchErr := group.Wait()
	records := make([]*kgo.Record, 0, len(completed))
	for _, r := range completed {
		if r != nil {
			records = append(records, r)
		}
	}
	if len(records) == 0 {
		return batchErr
	}
	ctx, cancel := context.WithTimeout(work, c.cfg.Timeout)
	defer cancel()
	if err := client.CommitRecords(ctx, records...); err != nil {
		return errors.Join(batchErr, fmt.Errorf("commit command offsets: %w", err))
	}
	return batchErr
}

func (c *Consumer) consume(ctx context.Context, r *kgo.Record) error {
	fields := propagation.MapCarrier{}
	for _, h := range r.Headers {
		fields[h.Key] = string(h.Value)
	}
	ctx = otel.GetTextMapPropagator().Extract(ctx, fields)
	ctx, span := otel.Tracer("trip-service/kafka").Start(ctx, "consume", trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.destination.name", r.Topic), attribute.Int("messaging.kafka.partition", int(r.Partition))))
	defer span.End()
	result, err := c.handle.Handle(ctx, r.Key, r.Value)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason, detail := tripcommands.Failure(err)
		span.SetStatus(codes.Error, reason)
		if err := c.producer.publish(ctx, deadLetter(c.cfg.DLQ, r, reason, detail, time.Now())); err != nil {
			return fmt.Errorf("publish command to DLQ: %w", err)
		}
		c.logger.ErrorContext(ctx, "command moved to DLQ", "topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "reason", reason)
		result = "dlq"
	}
	c.consumed.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	return nil
}

func deadLetter(topic string, r *kgo.Record, reason, detail string, now time.Time) *kgo.Record {
	header := append([]kgo.RecordHeader(nil), r.Headers...)
	header = append(header,
		kgo.RecordHeader{Key: "dlq.reason", Value: []byte(reason)},
		kgo.RecordHeader{Key: "dlq.error", Value: []byte(detail)},
		kgo.RecordHeader{Key: "dlq.original_topic", Value: []byte(r.Topic)},
		kgo.RecordHeader{Key: "dlq.original_partition", Value: strconv.AppendInt(nil, int64(r.Partition), 10)},
		kgo.RecordHeader{Key: "dlq.original_offset", Value: strconv.AppendInt(nil, r.Offset, 10)},
		kgo.RecordHeader{Key: "dlq.occurred_at", Value: []byte(now.UTC().Format(time.RFC3339Nano))},
	)
	return &kgo.Record{Topic: topic, Key: r.Key, Value: r.Value, Headers: header}
}

// WatchLag polls group offsets (not just the records fetched by this process).
func (c *Consumer) WatchLag(ctx context.Context) {
	cl, err := kgo.NewClient(kgo.SeedBrokers(c.cfg.Brokers...), kgo.DialTimeout(c.cfg.Timeout), kgo.RequestTimeoutOverhead(c.cfg.Timeout))
	if err != nil {
		c.logger.WarnContext(ctx, "initialize Kafka lag monitor", "error", err)
		return
	}
	defer cl.Close()
	admin := kadm.NewClient(cl)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.recordLag(ctx, admin)
		}
	}
}

func (c *Consumer) recordLag(ctx context.Context, admin *kadm.Client) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	data, err := admin.Lag(ctx, c.cfg.Group)
	if err != nil {
		return
	}
	group, ok := data[c.cfg.Group]
	if !ok || group.Error() != nil {
		return
	}
	var total int64
	for _, p := range group.Lag[c.cfg.Commands] {
		if p.Err != nil {
			return
		}
		total += max(0, p.Lag)
	}
	c.lag.Record(ctx, total)
}
