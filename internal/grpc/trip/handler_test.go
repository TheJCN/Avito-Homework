package tripgrpc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	position "github.com/TheJCN/Avito-Course/internal/domain/position"
	"github.com/TheJCN/Avito-Course/internal/domain/trip"
	pb "github.com/TheJCN/Avito-Course/internal/generated/trip/v1"
	"github.com/TheJCN/Avito-Course/internal/model"
)

type tripCreateFunc func(context.Context, model.CreateTrip) (model.CreateTripResult, error)

func (f tripCreateFunc) Execute(ctx context.Context, in model.CreateTrip) (model.CreateTripResult, error) {
	return f(ctx, in)
}

type tripFunc func(context.Context, uuid.UUID) (trip.Trip, error)

func (f tripFunc) Execute(ctx context.Context, id uuid.UUID) (trip.Trip, error) { return f(ctx, id) }

type positionCreateFunc func(context.Context, uuid.UUID, float64, float64, time.Time) (position.Position, error)

func (f positionCreateFunc) Execute(ctx context.Context, id uuid.UUID, lat, lon float64, at time.Time) (position.Position, error) {
	return f(ctx, id, lat, lon, at)
}

type positionListFunc func(context.Context, uuid.UUID) ([]position.Position, error)

func (f positionListFunc) Execute(ctx context.Context, id uuid.UUID) ([]position.Position, error) {
	return f(ctx, id)
}

func TestRPCs(t *testing.T) {
	t.Parallel()
	user, driver := uuid.New(), uuid.New()
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	value := trip.New(user, driver, 0, 0, 52, 40, 1200, at)
	completed := value.WithLastPositionAt(&at)
	if err := completed.Finish(at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	pos := position.Position{ID: 123, TripID: value.ID(), Latitude: 7, Longitude: 8, RecordedAt: at}
	h := New(
		tripCreateFunc(func(_ context.Context, m model.CreateTrip) (model.CreateTripResult, error) {
			if m.UserID != user || m.DriverID != driver || m.Price != 1200 {
				return model.CreateTripResult{}, trip.ErrInvalid
			}
			return model.CreateTripResult{Trip: value}, nil
		}),
		tripFunc(func(_ context.Context, id uuid.UUID) (trip.Trip, error) {
			if id != value.ID() {
				return trip.Trip{}, trip.ErrNotFound
			}
			return value, nil
		}),
		tripFunc(func(context.Context, uuid.UUID) (trip.Trip, error) { return completed, nil }),
		positionCreateFunc(func(_ context.Context, id uuid.UUID, lat, lon float64, when time.Time) (position.Position, error) {
			if id != pos.TripID || lat != pos.Latitude || lon != pos.Longitude || !when.Equal(at) {
				return position.Position{}, position.ErrInvalid
			}
			return pos, nil
		}),
		positionListFunc(func(context.Context, uuid.UUID) ([]position.Position, error) { return []position.Position{pos}, nil }),
	)
	client, conn := newTestClient(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	id := value.ID().String()
	created, err := client.CreateTrip(ctx, &pb.CreateTripRequest{UserId: user.String(), DriverId: driver.String(), StartPoint: &pb.Coordinates{}, EndPoint: &pb.Coordinates{Latitude: 52, Longitude: 40}, Price: 1200})
	if err != nil || created.GetId() != id || created.GetFinishedAt() != nil {
		t.Fatalf("create trip: %v %v", created, err)
	}
	got, err := client.GetTrip(ctx, &pb.GetTripRequest{TripId: id})
	if err != nil || got.GetPrice() != 1200 || !got.GetStartedAt().AsTime().Equal(at) {
		t.Fatalf("get trip: %v %v", got, err)
	}
	finished, err := client.FinishTrip(ctx, &pb.FinishTripRequest{TripId: id})
	if err != nil || finished.GetStatus() != pb.TripStatus_TRIP_STATUS_COMPLETED || finished.GetFinishedAt() == nil || finished.GetLastPositionAt() == nil {
		t.Fatalf("finish: %v %v", finished, err)
	}
	added, err := client.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, Coordinates: &pb.Coordinates{Latitude: 7, Longitude: 8}, RecordedAt: timestamppb.New(at)})
	if err != nil || added.GetId() != pos.ID {
		t.Fatalf("add position: %v %v", added, err)
	}
	listed, err := client.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id, Limit: 1})
	if err != nil || len(listed.GetPositions()) != 1 {
		t.Fatalf("list: %v %v", listed, err)
	}
	testInvalidRPCsAndHealth(t, ctx, client, conn, id)
}

func testInvalidRPCsAndHealth(t *testing.T, ctx context.Context, client pb.TripServiceClient, conn *grpc.ClientConn, id string) {
	t.Helper()
	_, err := client.GetTrip(ctx, &pb.GetTripRequest{TripId: uuid.NewString()})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("expected NotFound, got %v", err)
	}
	_, err = client.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, Coordinates: &pb.Coordinates{}})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", err)
	}
	gotHealth, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{Service: pb.TripService_ServiceDesc.ServiceName})
	if err != nil || gotHealth.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("health: %v %v", gotHealth, err)
	}
}

func TestMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		code codes.Code
	}{
		{trip.ErrInvalid, codes.InvalidArgument},
		{trip.ErrNotFound, codes.NotFound},
		{trip.ErrCompleted, codes.FailedPrecondition},
		{trip.ErrDriverBusy, codes.AlreadyExists},
		{errors.New("private implementation details"), codes.Internal},
	} {
		if actual := status.Code(mapError(tc.err)); actual != tc.code {
			t.Errorf("%v mapped to %v, want %v", tc.err, actual, tc.code)
		}
	}
	if timestamp(time.Time{}) != nil || optionalTimestamp(nil) != nil {
		t.Fatal("zero timestamps should be absent")
	}
}
