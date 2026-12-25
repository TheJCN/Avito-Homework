package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	HTTPAddress            string
	GRPCAddress            string
	DatabaseURL            string
	DatabaseMaxConns       int32
	DatabaseMinConns       int32
	DatabaseConnectTimeout time.Duration
	DatabaseQueryTimeout   time.Duration
	DatabaseMaxLifetime    time.Duration
	IdempotencyKeyTTL      time.Duration
	ShutdownTimeout        time.Duration
	HTTPReadTimeout        time.Duration
	HTTPReadHeaderTimeout  time.Duration
	HTTPWriteTimeout       time.Duration
	HTTPIdleTimeout        time.Duration
	LogLevel               string
	PositionStaleAfter     time.Duration
	PositionCheckInterval  time.Duration
	PositionWorkers        int32
	PositionQueueSize      int32
	PushGRPCAddress        string
	PushRequestTimeout     time.Duration
	Kafka                  Kafka
}

func Read() (Config, error) {
	var cfg Config
	var err error

	if cfg.HTTPAddress, err = required("HTTP_ADDR"); err != nil {
		return cfg, err
	}
	if cfg.GRPCAddress, err = required("GRPC_ADDR"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseURL, err = required("DATABASE_URL"); err != nil {
		return cfg, err
	}
	if cfg.LogLevel, err = required("LOG_LEVEL"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseMaxConns, err = integer("DATABASE_MAX_CONNS"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseMinConns, err = integer("DATABASE_MIN_CONNS"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseMaxConns < 1 || cfg.DatabaseMinConns < 0 || cfg.DatabaseMinConns > cfg.DatabaseMaxConns {
		return cfg, errors.New("invalid database pool size")
	}
	if cfg.DatabaseConnectTimeout, err = duration("DATABASE_CONNECT_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseQueryTimeout, err = duration("DATABASE_QUERY_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.DatabaseMaxLifetime, err = duration("DATABASE_MAX_CONN_LIFETIME"); err != nil {
		return cfg, err
	}
	if cfg.ShutdownTimeout, err = duration("SHUTDOWN_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.HTTPReadTimeout, err = duration("HTTP_READ_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.HTTPReadHeaderTimeout, err = duration("HTTP_READ_HEADER_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.HTTPWriteTimeout, err = duration("HTTP_WRITE_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.HTTPIdleTimeout, err = duration("HTTP_IDLE_TIMEOUT"); err != nil {
		return cfg, err
	}
	if cfg.PositionStaleAfter, err = duration("POSITION_STALE_AFTER"); err != nil {
		return cfg, err
	}
	if cfg.PositionCheckInterval, err = duration("POSITION_CHECK_INTERVAL"); err != nil {
		return cfg, err
	}
	if cfg.PositionWorkers, err = integer("POSITION_WORKERS"); err != nil || cfg.PositionWorkers < 1 {
		return cfg, errors.New("POSITION_WORKERS must be positive")
	}
	if cfg.PositionQueueSize, err = integer("POSITION_QUEUE_SIZE"); err != nil || cfg.PositionQueueSize < 1 {
		return cfg, errors.New("POSITION_QUEUE_SIZE must be positive")
	}
	if cfg.PushGRPCAddress, err = required("PUSH_GRPC_ADDR"); err != nil {
		return cfg, err
	}
	if cfg.PushRequestTimeout, err = duration("PUSH_REQUEST_TIMEOUT"); err != nil {
		return cfg, err
	}

	cfg.IdempotencyKeyTTL = 24 * time.Hour
	if os.Getenv("IDEMPOTENCY_KEY_TTL") != "" {
		if cfg.IdempotencyKeyTTL, err = duration("IDEMPOTENCY_KEY_TTL"); err != nil {
			return cfg, err
		}
	}
	cfg.Kafka, err = readKafka()
	return cfg, err
}

func required(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("%s is required", name)
	}

	return value, nil
}

func integer(name string) (int32, error) {
	value, err := required(name)
	if err != nil {
		return 0, err
	}

	number, err := strconv.ParseInt(value, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", name, err)
	}

	return int32(number), nil
}

func duration(name string) (time.Duration, error) {
	value, err := required(name)
	if err != nil {
		return 0, err
	}

	result, err := time.ParseDuration(value)
	if err != nil || result <= 0 {
		return 0, fmt.Errorf("invalid %s: %q", name, value)
	}

	return result, nil
}

type Kafka struct {
	Brokers  []string
	Events   string
	Commands string
	DLQ      string
	Group    string
	Timeout  time.Duration
}

func readKafka() (Kafka, error) {
	var cfg Kafka
	brokers, err := required("BROKER_BROKERS")
	if err != nil {
		return cfg, err
	}
	for broker := range strings.SplitSeq(brokers, ",") {
		broker = strings.TrimSpace(broker)
		if broker == "" {
			return cfg, errors.New("BROKER_BROKERS contains an empty address")
		}
		cfg.Brokers = append(cfg.Brokers, broker)
	}
	for _, entry := range []struct {
		name   string
		target *string
	}{
		{"TRIP_EVENTS_TOPIC", &cfg.Events},
		{"TRIP_COMMANDS_TOPIC", &cfg.Commands},
		{"TRIP_COMMANDS_DLQ_TOPIC", &cfg.DLQ},
		{"CONSUMER_GROUP", &cfg.Group},
	} {
		*entry.target, err = required(entry.name)
		if err != nil {
			return cfg, err
		}
	}
	if cfg.Events == cfg.Commands || cfg.Events == cfg.DLQ || cfg.Commands == cfg.DLQ {
		return cfg, errors.New("Kafka topics must be distinct")
	}
	cfg.Timeout, err = duration("KAFKA_IO_TIMEOUT")
	return cfg, err
}
