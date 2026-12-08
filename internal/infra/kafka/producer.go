package kafka

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/TheJCN/Avito-Course/internal/domain/trip"
)

const completedType = "trip.completed"

type Settings struct {
	Brokers                      []string
	Events, Commands, DLQ, Group string
	Timeout                      time.Duration
}

type Producer struct {
	send      func(context.Context, *kgo.Record) error
	close     func()
	cfg       Settings
	logger    *slog.Logger
	durations metric.Float64Histogram
	published metric.Int64Counter
}

func NewProducer(cfg Settings, logger *slog.Logger) (*Producer, error) {
	meter := otel.Meter("trip-service/kafka")
	duration, err := meter.Float64Histogram("messaging.publish.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	published, err := meter.Int64Counter("tripgo.events.published")
	if err != nil {
		return nil, err
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.DialTimeout(cfg.Timeout),
		kgo.RequestTimeoutOverhead(cfg.Timeout), kgo.ProduceRequestTimeout(cfg.Timeout),
		kgo.RequiredAcks(kgo.AllISRAcks()))
	if err != nil {
		return nil, fmt.Errorf("open Kafka producer: %w", err)
	}
	return &Producer{send: func(ctx context.Context, r *kgo.Record) error {
		return awaitProduce(ctx, r, client.TryProduce)
	}, close: client.Close, cfg: cfg, logger: logger, durations: duration, published: published}, nil
}

func (p *Producer) Close() { p.close() }

type completedEvent struct {
	ID         uuid.UUID `json:"event_id"`
	Type       string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

func completedRecord(topic string, t trip.Trip, now time.Time) (*kgo.Record, error) {
	finished := t.FinishedAt()
	if finished == nil {
		return nil, fmt.Errorf("completed trip has no finish time")
	}
	event := completedEvent{
		ID: uuid.New(), Type: completedType, TripID: t.ID(), UserID: t.UserID(),
		DriverID: t.DriverID(), Price: t.Price(), StartedAt: t.StartedAt().UTC(), FinishedAt: finished.UTC(), OccurredAt: now.UTC(),
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return &kgo.Record{
		Topic: topic, Key: []byte(event.TripID.String()), Value: payload,
		Headers: []kgo.RecordHeader{
			{Key: "event_type", Value: []byte(event.Type)},
			{Key: "event_id", Value: []byte(event.ID.String())},
			{Key: "content-type", Value: []byte("application/json")},
		},
	}, nil
}

func (p *Producer) PublishCompleted(ctx context.Context, t trip.Trip) {
	record, err := completedRecord(p.cfg.Events, t, time.Now())
	if err == nil {
		err = p.publish(ctx, record)
	}
	result := "ok"
	if err != nil {
		result = "error"
		p.logger.ErrorContext(ctx, "publish trip completed failed", "topic", p.cfg.Events, "error", err)
	}
	p.published.Add(ctx, 1, metric.WithAttributes(attribute.String("event_type", completedType), attribute.String("result", result)))
}

func (p *Producer) publish(ctx context.Context, r *kgo.Record) error {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()
	destination := attribute.String("messaging.destination.name", r.Topic)
	ctx, span := otel.Tracer("trip-service/kafka").Start(ctx, "publish", trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(destination))
	defer span.End()
	fields := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, fields)
	for key, value := range fields {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
	}
	start := time.Now()
	err := p.send(ctx, r)
	p.durations.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(destination))
	if err != nil {
		span.SetStatus(codes.Error, "broker did not confirm publish")
	}
	return err
}

// awaitProduce bounds the caller's wait, even when franz-go cannot safely
// cancel a record already sent to the broker by an idempotent producer.
func awaitProduce(ctx context.Context, record *kgo.Record, submit func(context.Context, *kgo.Record, func(*kgo.Record, error))) error {
	result := make(chan error, 1)
	submit(ctx, record, func(_ *kgo.Record, err error) { result <- err })
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
