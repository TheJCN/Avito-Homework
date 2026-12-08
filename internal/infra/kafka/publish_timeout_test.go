package kafka

import (
	"context"
	"errors"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestAwaitProduceReturnsOnCancelBeforeBrokerCallback(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var acknowledge func(*kgo.Record, error)
	err := awaitProduce(ctx, &kgo.Record{}, func(_ context.Context, _ *kgo.Record, callback func(*kgo.Record, error)) {
		acknowledge = callback
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled, got %v", err)
	}
	// A tardy callback must not block Kafka's serial promise worker.
	acknowledge(nil, nil)
}
