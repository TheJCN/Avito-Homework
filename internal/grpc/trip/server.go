package tripgrpc

import (
	"context"
	"log/slog"
	"runtime/debug"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	pb "github.com/TheJCN/Avito-Course/internal/generated/trip/v1"
)

func Server(handler pb.TripServiceServer, logger *slog.Logger) (*grpc.Server, *health.Server, error) {
	duration, err := otel.Meter("trip-service").Float64Histogram("rpc.server.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, nil, err
	}
	tracer := otel.Tracer("trip-service/grpc")
	server := grpc.NewServer(grpc.ChainUnaryInterceptor(
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			ctx = otel.GetTextMapPropagator().Extract(ctx, metadataCarrier(md))
			ctx, span := tracer.Start(ctx, info.FullMethod, trace.WithSpanKind(trace.SpanKindServer))
			defer span.End()
			start := time.Now()
			response, err := next(ctx, req)
			code := status.Code(err)
			attrs := []attribute.KeyValue{
				attribute.String("rpc.method", info.FullMethod),
				attribute.String("rpc.grpc.status_code", strconv.Itoa(int(code))),
			}
			span.SetAttributes(attrs...)
			if code == grpccodes.Internal || code == grpccodes.Unavailable || code == grpccodes.DeadlineExceeded {
				span.SetStatus(codes.Error, code.String())
			}
			elapsed := time.Since(start)
			duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
			logger.InfoContext(ctx, "gRPC request", "method", info.FullMethod, "status", code.String(), "duration_ms", elapsed.Milliseconds())
			return response, err
		},
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (res any, err error) {
			defer func() {
				if recover() != nil {
					logger.ErrorContext(ctx, "gRPC handler panic", "method", info.FullMethod, "stack", string(debug.Stack()))
					res, err = nil, status.Error(grpccodes.Internal, "internal error")
				}
			}()
			return next(ctx, req)
		},
	))
	pb.RegisterTripServiceServer(server, handler)
	healthServer := health.NewServer()
	healthServer.SetServingStatus(pb.TripService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, healthServer)
	reflection.Register(server)
	return server, healthServer, nil
}

type metadataCarrier metadata.MD

func (c metadataCarrier) Get(key string) string {
	values := metadata.MD(c).Get(key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
func (c metadataCarrier) Set(key, value string) { metadata.MD(c).Set(key, value) }
func (c metadataCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for key := range c {
		keys = append(keys, key)
	}
	return keys
}
