//go:build integration

package kafka

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJCN/Avito-Course/internal/consumer/tripcommands"
	"github.com/TheJCN/Avito-Course/internal/infra/postgres/transaction"
	"github.com/TheJCN/Avito-Course/internal/repository/commands"
	triprepo "github.com/TheJCN/Avito-Course/internal/repository/trip"
	"github.com/TheJCN/Avito-Course/internal/usecase/trip/create"
	"github.com/TheJCN/Avito-Course/internal/usecase/trip/finish"
)

func TestKafkaTripFlow(t *testing.T) {
	brokers, dsn := os.Getenv("KAFKA_INTEGRATION_BROKERS"), os.Getenv("KAFKA_INTEGRATION_DATABASE_URL")
	if brokers == "" || dsn == "" {
		t.Skip("requires dedicated Kafka and migrated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	suffix := uuid.NewString()
	cfg := Settings{
		Brokers: strings.Split(brokers, ","), Events: "events-" + suffix, Commands: "commands-" + suffix,
		DLQ: "dlq-" + suffix, Group: "trip-service-" + suffix, Timeout: 3 * time.Second,
	}
	wire, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer wire.Close()
	admin := kadm.NewClient(wire)
	topics := []string{cfg.Events, cfg.Commands, cfg.DLQ}
	made, err := admin.CreateTopics(ctx, 2, 1, nil, topics...)
	if err != nil || made.Error() != nil {
		t.Fatalf("create test topics: %v %v", err, made.Error())
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = admin.DeleteTopics(cleanup, topics...)
	}()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	p, err := NewProducer(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	tx := transaction.New(db, 3*time.Second)
	repo := triprepo.New(db, 3*time.Second)
	h := tripcommands.New(tx, commands.Inbox{}, create.New(repo, tx))
	c, err := NewConsumer(cfg, h, p, logger)
	if err != nil {
		t.Fatal(err)
	}
	stopCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(stopCtx, ctx) }()
	defer func() { stop(); <-done }()
	first, second, driver, customer := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	command := func(id uuid.UUID) []byte {
		payload, err := json.Marshal(map[string]any{
			"command_id": id, "driver_id": driver, "user_id": customer, "price": 300, "issued_at": time.Now().UTC(),
			"start_point": map[string]float64{"latitude": 56, "longitude": 60},
			"end_point":   map[string]float64{"latitude": 57, "longitude": 61},
		})
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	send := func(body []byte) {
		t.Helper()
		if err := wire.ProduceSync(ctx, &kgo.Record{Topic: cfg.Commands, Key: []byte(driver.String()), Value: body}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	body := command(first)
	send(body)
	send(body)
	send([]byte("{bad"))
	finishTrip := finish.WithPublisher(finish.New(repo, tx), p)
	tripID := waitForTrip(t, ctx, db, first)
	if _, err := finishTrip.Execute(ctx, tripID); err != nil {
		t.Fatal(err)
	}
	// The same driver can now start a new trip. These records use the same partition.
	send(command(second))
	_ = waitForTrip(t, ctx, db, second)
	waitForNoLag(t, ctx, admin, cfg)
	observed := readKafkaRecords(t, ctx, cfg)
	if !strings.Contains(string(observed[cfg.Events].Value), tripID.String()) || string(observed[cfg.Events].Key) != tripID.String() {
		t.Fatalf("missing or incorrect finish event: %q", observed[cfg.Events].Value)
	}
	if string(observed[cfg.DLQ].Value) != "{bad" {
		t.Fatalf("unexpected DLQ entry: %q", observed[cfg.DLQ].Value)
	}
	var tripCount int
	if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM trips WHERE driver_id=$1", driver).Scan(&tripCount); err != nil || tripCount != 2 {
		t.Fatalf("expected exactly two trips after duplicate delivery, got %d: %v", tripCount, err)
	}
}

func waitForTrip(t *testing.T, ctx context.Context, db *pgxpool.Pool, command uuid.UUID) uuid.UUID {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var id uuid.UUID
		if err := db.QueryRow(ctx, "SELECT trip_id FROM processed_commands WHERE command_id=$1", command).Scan(&id); err == nil {
			return id
		}
		select {
		case <-ctx.Done():
			t.Fatalf("command not processed: %s", command)
			return uuid.Nil
		case <-ticker.C:
		}
	}
}

func waitForNoLag(t *testing.T, ctx context.Context, admin *kadm.Client, cfg Settings) {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := admin.Lag(ctx, cfg.Group)
		group := data[cfg.Group]
		if err == nil && group.Error() == nil && group.Lag.Total() == 0 && len(group.Lag[cfg.Commands]) > 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("consumer lag did not reach zero")
		case <-ticker.C:
		}
	}
}

func readKafkaRecords(t *testing.T, ctx context.Context, cfg Settings) map[string]*kgo.Record {
	t.Helper()
	wire, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...), kgo.ConsumeTopics(cfg.Events, cfg.DLQ),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer wire.Close()
	records := map[string]*kgo.Record{}
	for len(records) < 2 {
		fetched := wire.PollRecords(ctx, 2)
		if err := fetched.Err(); err != nil {
			t.Fatal(err)
		}
		fetched.EachRecord(func(r *kgo.Record) { records[r.Topic] = r })
	}
	return records
}
