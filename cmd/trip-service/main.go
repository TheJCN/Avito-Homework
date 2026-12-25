package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	grpchealth "google.golang.org/grpc/health"

	"github.com/TheJCN/Avito-Course/internal/config"
	"github.com/TheJCN/Avito-Course/internal/consumer/tripcommands"
	pushgateway "github.com/TheJCN/Avito-Course/internal/gateway/push"
	tripgrpc "github.com/TheJCN/Avito-Course/internal/grpc/trip"
	"github.com/TheJCN/Avito-Course/internal/http/health"
	"github.com/TheJCN/Avito-Course/internal/http/middleware"
	positioncreatehttp "github.com/TheJCN/Avito-Course/internal/http/position/create"
	positionlisthttp "github.com/TheJCN/Avito-Course/internal/http/position/list"
	"github.com/TheJCN/Avito-Course/internal/http/router"
	createhttp "github.com/TheJCN/Avito-Course/internal/http/trip/create"
	finishhttp "github.com/TheJCN/Avito-Course/internal/http/trip/finish"
	gethttp "github.com/TheJCN/Avito-Course/internal/http/trip/get"
	"github.com/TheJCN/Avito-Course/internal/infra/kafka"
	"github.com/TheJCN/Avito-Course/internal/infra/postgres/transaction"
	"github.com/TheJCN/Avito-Course/internal/infra/telemetry"
	"github.com/TheJCN/Avito-Course/internal/repository/commands"
	positionrepository "github.com/TheJCN/Avito-Course/internal/repository/position"
	triprepository "github.com/TheJCN/Avito-Course/internal/repository/trip"
	positioncreateusecase "github.com/TheJCN/Avito-Course/internal/usecase/position/create"
	positionlistusecase "github.com/TheJCN/Avito-Course/internal/usecase/position/list"
	createusecase "github.com/TheJCN/Avito-Course/internal/usecase/trip/create"
	finishusecase "github.com/TheJCN/Avito-Course/internal/usecase/trip/finish"
	getusecase "github.com/TheJCN/Avito-Course/internal/usecase/trip/get"
	positionworkers "github.com/TheJCN/Avito-Course/internal/worker/positions"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Read()
	if err != nil {
		return err
	}

	logger, err := setupLogger(cfg.LogLevel)
	if err != nil {
		return err
	}
	metrics, shutdownTelemetry, err := telemetry.New(context.Background(), logger)
	if err != nil {
		return fmt.Errorf("start telemetry: %w", err)
	}
	var shutdownDeadline time.Time
	defer func() {
		if shutdownDeadline.IsZero() {
			shutdownDeadline = time.Now().Add(cfg.ShutdownTimeout)
		}
		shutdownCtx, cancel := context.WithDeadline(context.Background(), shutdownDeadline)
		defer cancel()
		if err := shutdownTelemetry(shutdownCtx); err != nil {
			logger.Error("stop telemetry", "error", err)
		}
	}()
	kafkaConfig := kafka.Settings(cfg.Kafka)
	producer, err := kafka.NewProducer(kafkaConfig, logger)
	if err != nil {
		return fmt.Errorf("start Kafka producer: %w", err)
	}
	defer producer.Close()

	servers, pool, workers, pushClient, err := newServer(context.Background(), cfg, logger, metrics, producer)
	if err != nil {
		return err
	}
	defer pool.Close()
	defer closePushClient(pushClient, logger)

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	httpListener, err := net.Listen("tcp", cfg.HTTPAddress)
	if err != nil {
		return fmt.Errorf("bind HTTP: %w", err)
	}
	defer httpListener.Close()
	grpcListener, err := net.Listen("tcp", cfg.GRPCAddress)
	if err != nil {
		return fmt.Errorf("bind gRPC: %w", err)
	}
	defer grpcListener.Close()
	if err := workers.Start(context.Background()); err != nil {
		return fmt.Errorf("start position workers: %w", err)
	}

	consumerStop, stopConsumer := context.WithCancel(context.Background())
	defer stopConsumer()
	consumerWork, cancelConsumerWork := context.WithCancel(context.Background())
	defer cancelConsumerWork()
	consumerDone := make(chan struct{})
	lagDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		servers.consumer.Run(consumerStop, consumerWork)
	}()
	go func() {
		defer close(lagDone)
		servers.consumer.WatchLag(consumerStop)
	}()

	serveErrors := make(chan error, 2)
	go func() { serveErrors <- serveError("HTTP", servers.http.Serve(httpListener), http.ErrServerClosed) }()
	go func() { serveErrors <- serveError("gRPC", servers.grpc.Serve(grpcListener), grpc.ErrServerStopped) }()
	logger.Info("service started", "http_address", cfg.HTTPAddress, "grpc_address", cfg.GRPCAddress)

	var serveErr error
	remaining := cap(serveErrors)
	select {
	case <-signalCtx.Done():
	case serveErr = <-serveErrors:
		remaining--
	}

	shutdownDeadline = time.Now().Add(cfg.ShutdownTimeout)
	shutdownCtx, cancel := context.WithDeadline(context.Background(), shutdownDeadline)
	defer cancel()

	stopConsumer()
	stopWorkDeadline := context.AfterFunc(shutdownCtx, cancelConsumerWork)
	defer stopWorkDeadline()
	workers.StopScanner()
	servers.health.Shutdown()
	httpDone := make(chan error, 1)
	grpcDone := make(chan struct{})
	go func() { httpDone <- servers.http.Shutdown(shutdownCtx) }()
	go func() {
		servers.grpc.GracefulStop()
		close(grpcDone)
	}()
	select {
	case <-grpcDone:
	case <-shutdownCtx.Done():
		logger.Error("gRPC shutdown deadline exceeded")
		servers.grpc.Stop()
		<-grpcDone
	}
	if err := <-httpDone; err != nil {
		logger.Error("HTTP shutdown failed", "error", err)
		if closeErr := servers.http.Close(); closeErr != nil {
			logger.Error("close HTTP server", "error", closeErr)
		}
	}
	for range remaining {
		serveErr = errors.Join(serveErr, <-serveErrors)
	}
	if err := workers.Drain(shutdownCtx); err != nil {
		logger.Error("drain position workers", "error", err)
	}
	<-consumerDone
	<-lagDone
	logger.Info("service stopped")
	return serveErr
}

func serveError(name string, err, stopped error) error {
	if err == nil || errors.Is(err, stopped) {
		return nil
	}
	return fmt.Errorf("serve %s: %w", name, err)
}

func setupLogger(logLevel string) (*slog.Logger, error) {
	level := new(slog.Level)
	if err := level.UnmarshalText([]byte(logLevel)); err != nil {
		return nil, fmt.Errorf("invalid LOG_LEVEL: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})).With("service", "trip-service")
	return telemetry.WithTraceContext(logger), nil
}

type transports struct {
	http     *http.Server
	grpc     *grpc.Server
	health   *grpchealth.Server
	consumer *kafka.Consumer
}

func newServer(ctx context.Context, cfg config.Config, logger *slog.Logger, metrics *telemetry.Metrics, producer *kafka.Producer) (transports, *pgxpool.Pool, *positionworkers.Pool, *pushgateway.Client, error) {
	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return transports{}, nil, nil, nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	poolConfig.MaxConns = cfg.DatabaseMaxConns
	poolConfig.MinConns = cfg.DatabaseMinConns
	poolConfig.MaxConnLifetime = cfg.DatabaseMaxLifetime
	poolConfig.ConnConfig.ConnectTimeout = cfg.DatabaseConnectTimeout
	poolConfig.ConnConfig.Tracer = otelpgx.NewTracer()

	connectCtx, cancel := context.WithTimeout(ctx, cfg.DatabaseConnectTimeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(connectCtx, poolConfig)
	if err != nil {
		return transports{}, nil, nil, nil, fmt.Errorf("open database: %w", err)
	}
	if err := pool.Ping(connectCtx); err != nil {
		pool.Close()
		return transports{}, nil, nil, nil, fmt.Errorf("ping database: %w", err)
	}
	if err := otelpgx.RecordStats(pool); err != nil {
		pool.Close()
		return transports{}, nil, nil, nil, fmt.Errorf("start database metrics: %w", err)
	}

	repository := triprepository.New(pool, cfg.DatabaseQueryTimeout)
	positionsRepository := positionrepository.New(pool, cfg.DatabaseQueryTimeout)
	transactionManager := transaction.New(pool, cfg.DatabaseQueryTimeout)
	pushClient, err := pushgateway.New(cfg.PushGRPCAddress, cfg.PushRequestTimeout)
	if err != nil {
		pool.Close()
		return transports{}, nil, nil, nil, fmt.Errorf("create push client: %w", err)
	}
	workers, err := positionworkers.New(positionworkers.Config{
		StaleAfter:     cfg.PositionStaleAfter,
		RequestTimeout: cfg.PushRequestTimeout,
		Workers:        int(cfg.PositionWorkers),
		QueueSize:      int(cfg.PositionQueueSize),
	}, repository, pushClient, positionworkers.NewTicker(cfg.PositionCheckInterval), logger, metrics)
	if err != nil {
		pool.Close()
		closePushClient(pushClient, logger)
		return transports{}, nil, nil, nil, fmt.Errorf("create position workers: %w", err)
	}
	create := createusecase.NewWithTTL(repository, transactionManager, cfg.IdempotencyKeyTTL, metrics)
	get := getusecase.New(repository)
	finish := finishusecase.WithPublisher(finishusecase.New(repository, transactionManager, metrics), producer)
	consumer, err := kafka.NewConsumer(kafka.Settings(cfg.Kafka), tripcommands.New(transactionManager, commands.Inbox{}, create), producer, logger)
	if err != nil {
		pool.Close()
		closePushClient(pushClient, logger)
		return transports{}, nil, nil, nil, fmt.Errorf("create Kafka consumer: %w", err)
	}
	positionCreate := positioncreateusecase.NewWithObservers(positionsRepository, repository, transactionManager, workers, metrics)
	positionList := positionlistusecase.New(positionsRepository, repository)
	metricMiddleware, err := middleware.Metrics()
	if err != nil {
		pool.Close()
		closePushClient(pushClient, logger)
		return transports{}, nil, nil, nil, fmt.Errorf("create HTTP metrics: %w", err)
	}
	handler := router.NewWithPositions(
		logger,
		createhttp.New(create),
		gethttp.New(get),
		finishhttp.New(finish),
		positioncreatehttp.New(positionCreate),
		positionlisthttp.New(positionList),
		health.New(pool, cfg.DatabaseQueryTimeout),
		middleware.Tracing(),
		middleware.Logging(logger),
		metricMiddleware,
		middleware.Recover(logger),
	)

	grpcServer, grpcHealth, err := tripgrpc.Server(tripgrpc.New(create, get, finish, positionCreate, positionList), logger)
	if err != nil {
		pool.Close()
		closePushClient(pushClient, logger)
		return transports{}, nil, nil, nil, fmt.Errorf("create gRPC server: %w", err)
	}
	httpServer := &http.Server{
		Addr:              cfg.HTTPAddress,
		Handler:           handler,
		ReadTimeout:       cfg.HTTPReadTimeout,
		ReadHeaderTimeout: cfg.HTTPReadHeaderTimeout,
		WriteTimeout:      cfg.HTTPWriteTimeout,
		IdleTimeout:       cfg.HTTPIdleTimeout,
	}
	return transports{http: httpServer, grpc: grpcServer, health: grpcHealth, consumer: consumer}, pool, workers, pushClient, nil
}

func closePushClient(client *pushgateway.Client, logger *slog.Logger) {
	if err := client.Close(); err != nil {
		logger.Error("close push client", "error", err)
	}
}
