package domain

import "context"

type ErrorKind string

func (kind ErrorKind) Error() string { return string(kind) }

const (
	ErrNotFound   ErrorKind = "not found"
	ErrForbidden  ErrorKind = "forbidden"
	ErrValidation ErrorKind = "validation error"
	ErrConflict   ErrorKind = "conflict"
	ErrReadOnly   ErrorKind = "read-only transaction"
)

type Store interface {
	WithinTx(context.Context, func(Repository) error) error
	Read(context.Context, func(Repository) error) error
}

type Repository interface {
	DeleteUserData(context.Context, UserID) error
	ListActivities(context.Context, UserID, bool) ([]Activity, error)
	WalkActivities(context.Context, UserID, int, func(Activity) error) error
	GetActivity(context.Context, UserID, int64) (Activity, error)
	CreateActivity(context.Context, UserID, Activity) (Activity, error)
	UpdateActivity(context.Context, UserID, Activity) (Activity, error)
	DeleteActivity(context.Context, UserID, int64) error
	ListBookings(context.Context, UserID, Date, Date) ([]Booking, error)
	ListBookingsOnDay(context.Context, UserID, Date) ([]Booking, error)
	ListAllBookings(context.Context, UserID) ([]Booking, error)
	WalkBookings(context.Context, UserID, int, func(Booking) error) error
	GetBooking(context.Context, UserID, int64) (Booking, error)
	CreateBooking(context.Context, UserID, Booking) (Booking, error)
	UpdateBooking(context.Context, UserID, Booking) (Booking, error)
	DeleteBooking(context.Context, UserID, int64) error
}
