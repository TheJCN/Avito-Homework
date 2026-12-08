package tripgrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	position "github.com/TheJCN/Avito-Course/internal/domain/position"
	"github.com/TheJCN/Avito-Course/internal/domain/trip"
	pb "github.com/TheJCN/Avito-Course/internal/generated/trip/v1"
	"github.com/TheJCN/Avito-Course/internal/model"
)

func newTestClient(t *testing.T, h *Handler) (pb.TripServiceClient, *grpc.ClientConn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, healthSrv, err := Server(h, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		healthSrv.Shutdown()
		server.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
	})
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	return pb.NewTripServiceClient(conn), conn
}

func errorHandler(err error) *Handler {
	op := tripFunc(func(context.Context, uuid.UUID) (trip.Trip, error) { return trip.Trip{}, err })
	return New(
		tripCreateFunc(func(context.Context, model.CreateTrip) (model.CreateTripResult, error) {
			return model.CreateTripResult{}, err
		}),
		op, op,
		positionCreateFunc(func(context.Context, uuid.UUID, float64, float64, time.Time) (position.Position, error) {
			return position.Position{}, err
		}),
		positionListFunc(func(context.Context, uuid.UUID) ([]position.Position, error) { return nil, err }),
	)
}

type testCall func(context.Context, pb.TripServiceClient) error

func wireCalls() map[string]testCall {
	id := uuid.NewString()
	return map[string]testCall{
		"CreateTrip": func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.CreateTrip(ctx, &pb.CreateTripRequest{UserId: id, DriverId: uuid.NewString(), StartPoint: &pb.Coordinates{}, EndPoint: &pb.Coordinates{}, Price: 1})
			return err
		},
		"GetTrip": func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.GetTrip(ctx, &pb.GetTripRequest{TripId: id})
			return err
		},
		"FinishTrip": func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.FinishTrip(ctx, &pb.FinishTripRequest{TripId: id})
			return err
		},
		"AddPosition": func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, Coordinates: &pb.Coordinates{}, RecordedAt: timestamppb.New(time.Unix(5, 0))})
			return err
		},
		"ListPositions": func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id})
			return err
		},
	}
}

func TestRPCErrorContractOverTheWire(t *testing.T) {
	for _, item := range []struct {
		code codes.Code
		err  error
		text string
	}{
		{codes.InvalidArgument, trip.ErrInvalid, "validation failed"},
		{codes.InvalidArgument, position.ErrInvalid, "validation failed"},
		{codes.NotFound, trip.ErrNotFound, "trip not found"},
		{codes.FailedPrecondition, trip.ErrCompleted, "trip already completed"},
		{codes.AlreadyExists, trip.ErrDriverBusy, "driver already has an active trip"},
		{codes.Internal, errors.New("private upstream text"), "internal error"},
		{codes.Canceled, context.Canceled, "request canceled"},
		{codes.DeadlineExceeded, context.DeadlineExceeded, "request deadline exceeded"},
	} {
		t.Run(item.code.String()+"/"+item.err.Error(), func(t *testing.T) {
			client, _ := newTestClient(t, errorHandler(fmt.Errorf("private wrapped error: %w", item.err)))
			for name, call := range wireCalls() {
				t.Run(name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					result := status.Convert(call(ctx, client))
					if result.Code() != item.code || result.Message() != item.text {
						t.Fatalf("got %s %q, want %s %q", result.Code(), result.Message(), item.code, item.text)
					}
				})
			}
		})
	}
}

func TestRPCRejectsMalformedRequestsBeforeCallingUsecase(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	// Nobody may reach a usecase in this test: its result would otherwise be Internal.
	c, _ := newTestClient(t, errorHandler(errors.New("must not reach usecase")))
	epoch := &timestamppb.Timestamp{}
	badTS := &timestamppb.Timestamp{Nanos: -1}
	for _, tc := range []struct {
		name string
		call testCall
	}{
		{"create empty", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.CreateTrip(ctx, &pb.CreateTripRequest{})
			return err
		}},
		{"create missing coordinates", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.CreateTrip(ctx, &pb.CreateTripRequest{UserId: id, DriverId: id, StartPoint: &pb.Coordinates{}})
			return err
		}},
		{"create nonfinite", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.CreateTrip(ctx, &pb.CreateTripRequest{UserId: id, DriverId: id, StartPoint: &pb.Coordinates{}, EndPoint: &pb.Coordinates{Latitude: math.NaN()}})
			return err
		}},
		{"get malformed UUID", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.GetTrip(ctx, &pb.GetTripRequest{TripId: "invalid"})
			return err
		}},
		{"finish zero UUID", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.FinishTrip(ctx, &pb.FinishTripRequest{TripId: uuid.Nil.String()})
			return err
		}},
		{"position missing recorded_at", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, Coordinates: &pb.Coordinates{}})
			return err
		}},
		{"position missing coordinates", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, RecordedAt: epoch})
			return err
		}},
		{"position malformed time", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.AddPosition(ctx, &pb.AddPositionRequest{TripId: id, Coordinates: &pb.Coordinates{}, RecordedAt: badTS})
			return err
		}},
		{"list missing UUID", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{})
			return err
		}},
		{"list negative limit", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id, Limit: -1})
			return err
		}},
		{"list malformed from", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id, From: badTS})
			return err
		}},
		{"list malformed to", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id, To: badTS})
			return err
		}},
		{"list reversed window", func(ctx context.Context, c pb.TripServiceClient) error {
			_, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id, From: &timestamppb.Timestamp{Seconds: 1}, To: epoch})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := tc.call(ctx, c); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("expected InvalidArgument, got %v", err)
			}
		})
	}
}

func TestCreateConversionBothDirections(t *testing.T) {
	t.Parallel()
	user, driver := uuid.New(), uuid.New()
	at := time.Date(2026, 1, 1, 12, 34, 56, 123, time.FixedZone("test", 3*3600))
	data := model.CreateTrip{
		UserID: user, DriverID: driver, Price: 1234,
		StartLatitude: 0, StartLongitude: -60.123, EndLatitude: 57.5, EndLongitude: 0,
	}
	value := trip.New(user, driver, data.StartLatitude, data.StartLongitude, data.EndLatitude, data.EndLongitude, data.Price, at)
	received := make(chan model.CreateTrip, 1)
	c, _ := newTestClient(t, New(tripCreateFunc(func(_ context.Context, m model.CreateTrip) (model.CreateTripResult, error) {
		received <- m
		return model.CreateTripResult{Trip: value}, nil
	}), nil, nil, nil, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	begin, end := &pb.Coordinates{Longitude: data.StartLongitude}, &pb.Coordinates{Latitude: data.EndLatitude}
	got, err := c.CreateTrip(ctx, &pb.CreateTripRequest{UserId: user.String(), DriverId: driver.String(), StartPoint: begin, EndPoint: end, Price: data.Price})
	if err != nil {
		t.Fatal(err)
	}
	in := <-received
	if in.UserID != data.UserID || in.DriverID != data.DriverID || in.Price != data.Price || in.StartLatitude != data.StartLatitude ||
		in.StartLongitude != data.StartLongitude || in.EndLatitude != data.EndLatitude || in.EndLongitude != data.EndLongitude ||
		in.IdempotencyKey != nil || in.RequestHash != nil {
		t.Fatalf("proto → model: %+v", in)
	}
	want := &pb.Trip{
		Id: value.ID().String(), UserId: user.String(), DriverId: driver.String(), Price: data.Price,
		StartPoint: begin, EndPoint: end, Status: pb.TripStatus_TRIP_STATUS_ACTIVE, StartedAt: timestamppb.New(at.UTC()),
	}
	if !proto.Equal(got, want) {
		t.Fatalf("domain → proto: got %v, want %v", got, want)
	}
}

func TestPositionConversionAndListBoundaries(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	epoch := time.Unix(0, 0).UTC()
	next := epoch.Add(time.Second)
	p1 := position.Position{ID: 1, TripID: id, Latitude: -45.5, Longitude: 0, RecordedAt: epoch}
	p2 := position.Position{ID: 2, TripID: id, Latitude: 1, Longitude: 2, RecordedAt: next}
	p3 := position.Position{ID: 3, TripID: id, RecordedAt: next.Add(time.Second)}
	received := make(chan position.Position, 1)
	c, _ := newTestClient(t, New(nil, nil, nil,
		positionCreateFunc(func(_ context.Context, i uuid.UUID, la, lo float64, at time.Time) (position.Position, error) {
			received <- position.Position{ID: 1, TripID: i, Latitude: la, Longitude: lo, RecordedAt: at}
			return p1, nil
		}),
		positionListFunc(func(context.Context, uuid.UUID) ([]position.Position, error) {
			return []position.Position{p1, p2, p3}, nil
		}),
	))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got, err := c.AddPosition(ctx, &pb.AddPositionRequest{TripId: id.String(), Coordinates: &pb.Coordinates{Latitude: p1.Latitude}, RecordedAt: &timestamppb.Timestamp{}})
	if err != nil {
		t.Fatal(err)
	}
	if actual := <-received; actual != p1 {
		t.Fatalf("proto → domain: got %+v, want %+v", actual, p1)
	}
	want := &pb.Position{Id: p1.ID, TripId: id.String(), Coordinates: &pb.Coordinates{Latitude: p1.Latitude}, RecordedAt: &timestamppb.Timestamp{}}
	if !proto.Equal(got, want) {
		t.Fatalf("domain → proto: got %v, want %v", got, want)
	}
	for _, item := range []struct {
		name     string
		from, to *timestamppb.Timestamp
		limit    int32
		ids      []int64
	}{
		{"omitted bounds and zero limit", nil, nil, 0, []int64{1, 2, 3}},
		{"includes both ends", timestamppb.New(epoch), timestamppb.New(next), 0, []int64{1, 2}},
		{"zero timestamp is epoch, not absence", nil, timestamppb.New(epoch), 0, []int64{1}},
		{"limit after filtering", timestamppb.New(next), nil, 1, []int64{2}},
	} {
		t.Run(item.name, func(t *testing.T) {
			resp, err := c.ListPositions(ctx, &pb.ListPositionsRequest{TripId: id.String(), From: item.from, To: item.to, Limit: item.limit})
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.GetPositions()) != len(item.ids) {
				t.Fatalf("unexpected response: %v", resp)
			}
			for i, want := range item.ids {
				if resp.GetPositions()[i].GetId() != want {
					t.Errorf("position %d: %v", i, resp.GetPositions()[i])
				}
			}
		})
	}
}

func TestDomainZeroTimesAreOmitted(t *testing.T) {
	t.Parallel()
	zero := time.Time{}
	id := uuid.New()
	value := trip.Restore(id, id, id, 0, 0, 0, 0, 0, trip.StatusCompleted, zero, &zero, zero, zero).WithLastPositionAt(&zero)
	for name, value := range map[string]*timestamppb.Timestamp{
		"started": tripResponse(value).GetStartedAt(), "finished": tripResponse(value).GetFinishedAt(),
		"last position": tripResponse(value).GetLastPositionAt(), "recorded": positionResponse(position.Position{}).GetRecordedAt(),
	} {
		if value != nil {
			t.Errorf("%s: expected absent timestamp; got %v", name, value)
		}
	}
}
