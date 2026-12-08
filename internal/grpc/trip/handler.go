package tripgrpc

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	position "github.com/TheJCN/Avito-Course/internal/domain/position"
	"github.com/TheJCN/Avito-Course/internal/domain/trip"
	pb "github.com/TheJCN/Avito-Course/internal/generated/trip/v1"
	"github.com/TheJCN/Avito-Course/internal/model"
)

type tripCreator interface {
	Execute(context.Context, model.CreateTrip) (model.CreateTripResult, error)
}
type tripOperation interface {
	Execute(context.Context, uuid.UUID) (trip.Trip, error)
}
type positionCreator interface {
	Execute(context.Context, uuid.UUID, float64, float64, time.Time) (position.Position, error)
}
type positionLister interface {
	Execute(context.Context, uuid.UUID) ([]position.Position, error)
}

type Handler struct {
	pb.UnimplementedTripServiceServer
	create      tripCreator
	get, finish tripOperation
	add         positionCreator
	list        positionLister
}

func New(create tripCreator, get, finish tripOperation, add positionCreator, list positionLister) *Handler {
	return &Handler{create: create, get: get, finish: finish, add: add, list: list}
}

func (h *Handler) CreateTrip(ctx context.Context, req *pb.CreateTripRequest) (*pb.Trip, error) {
	user, err := parseID(req.GetUserId())
	if err != nil {
		return nil, err
	}
	driver, err := parseID(req.GetDriverId())
	if err != nil {
		return nil, err
	}
	start, end := req.GetStartPoint(), req.GetEndPoint()
	if !finitePoint(start) || !finitePoint(end) {
		return nil, status.Error(codes.InvalidArgument, "valid start and end coordinates are required")
	}
	result, err := h.create.Execute(ctx, model.CreateTrip{
		UserID: user, DriverID: driver, Price: req.GetPrice(),
		StartLatitude: start.GetLatitude(), StartLongitude: start.GetLongitude(),
		EndLatitude: end.GetLatitude(), EndLongitude: end.GetLongitude(),
	})
	if err != nil {
		return nil, mapError(err)
	}
	return tripResponse(result.Trip), nil
}

func (h *Handler) GetTrip(ctx context.Context, req *pb.GetTripRequest) (*pb.Trip, error) {
	return runTrip(ctx, h.get, req.GetTripId())
}

func (h *Handler) FinishTrip(ctx context.Context, req *pb.FinishTripRequest) (*pb.Trip, error) {
	return runTrip(ctx, h.finish, req.GetTripId())
}

func runTrip(ctx context.Context, usecase tripOperation, idString string) (*pb.Trip, error) {
	id, err := parseID(idString)
	if err != nil {
		return nil, err
	}
	value, err := usecase.Execute(ctx, id)
	if err != nil {
		return nil, mapError(err)
	}
	return tripResponse(value), nil
}

func (h *Handler) AddPosition(ctx context.Context, req *pb.AddPositionRequest) (*pb.Position, error) {
	id, err := parseID(req.GetTripId())
	if err != nil {
		return nil, err
	}
	point, at := req.GetCoordinates(), req.GetRecordedAt()
	if !finitePoint(point) || at == nil || at.CheckValid() != nil {
		return nil, status.Error(codes.InvalidArgument, "valid coordinates and recorded_at are required")
	}
	value, err := h.add.Execute(ctx, id, point.GetLatitude(), point.GetLongitude(), at.AsTime())
	if err != nil {
		return nil, mapError(err)
	}
	return positionResponse(value), nil
}

func (h *Handler) ListPositions(ctx context.Context, req *pb.ListPositionsRequest) (*pb.ListPositionsResponse, error) {
	id, err := parseID(req.GetTripId())
	if err != nil {
		return nil, err
	}
	from, to, limit := req.GetFrom(), req.GetTo(), req.GetLimit()
	if limit < 0 || (from != nil && from.CheckValid() != nil) || (to != nil && to.CheckValid() != nil) ||
		(from != nil && to != nil && from.AsTime().After(to.AsTime())) {
		return nil, status.Error(codes.InvalidArgument, "invalid position filters")
	}
	positions, err := h.list.Execute(ctx, id)
	if err != nil {
		return nil, mapError(err)
	}
	out := &pb.ListPositionsResponse{}
	for _, p := range positions {
		if (from != nil && p.RecordedAt.Before(from.AsTime())) || (to != nil && p.RecordedAt.After(to.AsTime())) {
			continue
		}
		out.Positions = append(out.Positions, positionResponse(p))
		if limit > 0 && len(out.Positions) == int(limit) {
			break
		}
	}
	return out, nil
}

func parseID(value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, status.Error(codes.InvalidArgument, "valid UUID is required")
	}
	return id, nil
}

func finitePoint(p *pb.Coordinates) bool {
	return p != nil && !math.IsNaN(p.Latitude) && !math.IsNaN(p.Longitude) &&
		!math.IsInf(p.Latitude, 0) && !math.IsInf(p.Longitude, 0)
}

func mapError(err error) error {
	switch {
	case errors.Is(err, trip.ErrInvalid), errors.Is(err, position.ErrInvalid):
		return status.Error(codes.InvalidArgument, "validation failed")
	case errors.Is(err, trip.ErrNotFound):
		return status.Error(codes.NotFound, "trip not found")
	case errors.Is(err, trip.ErrCompleted):
		return status.Error(codes.FailedPrecondition, "trip already completed")
	case errors.Is(err, trip.ErrDriverBusy):
		return status.Error(codes.AlreadyExists, "driver already has an active trip")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "request deadline exceeded")
	default:
		return status.Error(codes.Internal, "internal error")
	}
}

func timestamp(value time.Time) *timestamppb.Timestamp {
	if value.IsZero() {
		return nil
	}
	return timestamppb.New(value)
}

func optionalTimestamp(value *time.Time) *timestamppb.Timestamp {
	if value == nil {
		return nil
	}
	return timestamp(*value)
}

func tripResponse(t trip.Trip) *pb.Trip {
	state := pb.TripStatus_TRIP_STATUS_UNSPECIFIED
	switch t.Status() {
	case trip.StatusActive:
		state = pb.TripStatus_TRIP_STATUS_ACTIVE
	case trip.StatusCompleted:
		state = pb.TripStatus_TRIP_STATUS_COMPLETED
	}
	return &pb.Trip{
		Id: t.ID().String(), UserId: t.UserID().String(), DriverId: t.DriverID().String(),
		StartPoint: &pb.Coordinates{Latitude: t.StartLatitude(), Longitude: t.StartLongitude()},
		EndPoint:   &pb.Coordinates{Latitude: t.EndLatitude(), Longitude: t.EndLongitude()},
		Price:      t.Price(), Status: state, StartedAt: timestamp(t.StartedAt()),
		FinishedAt: optionalTimestamp(t.FinishedAt()), LastPositionAt: optionalTimestamp(t.LastPositionAt()),
	}
}

func positionResponse(p position.Position) *pb.Position {
	return &pb.Position{
		Id: p.ID, TripId: p.TripID.String(),
		Coordinates: &pb.Coordinates{Latitude: p.Latitude, Longitude: p.Longitude}, RecordedAt: timestamp(p.RecordedAt),
	}
}
