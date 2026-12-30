package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/activity"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/auth"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/backup"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/booking"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type router struct {
	activities *activity.Service
	bookings   *booking.Service
	analysis   *analysis.Service
	backup     *backup.Service
}

func NewRouter(verifier auth.Verifier, activities *activity.Service, bookings *booking.Service, analyses *analysis.Service, backups *backup.Service) http.Handler {
	api := &router{activities: activities, bookings: bookings, analysis: analyses, backup: backups}
	protected := http.NewServeMux()
	protected.HandleFunc("GET /activities", api.listActivities)
	protected.HandleFunc("POST /activities", requireContentType("application/json", api.createActivity))
	protected.HandleFunc("GET /activities/{id}", api.getActivity)
	protected.HandleFunc("PATCH /activities/{id}", requireContentType("application/json", api.changeActivity))
	protected.HandleFunc("DELETE /activities/{id}", api.deleteActivity)
	protected.HandleFunc("GET /bookings", api.listBookings)
	protected.HandleFunc("POST /bookings", requireContentType("application/json", api.createBooking))
	protected.HandleFunc("PUT /bookings", requireContentType("application/json", api.addBreak))
	protected.HandleFunc("GET /bookings/{id}", api.getBooking)
	protected.HandleFunc("PATCH /bookings/{id}", requireContentType("application/json", api.changeBooking))
	protected.HandleFunc("DELETE /bookings/{id}", api.deleteBooking)
	protected.HandleFunc("GET /analysis/{analyzer}", api.runAnalysis)
	protected.HandleFunc("GET /backup", limitBackupRequests(api.exportBackup))
	protected.HandleFunc("PUT /backup", requireContentType("application/zip", limitBackupRequests(api.restoreBackup)))
	mux := http.NewServeMux()
	public := http.NewServeMux()
	public.HandleFunc("GET /licenses", licenses)
	public.HandleFunc("GET /docs", swaggerDocs)
	mux.Handle("/licenses", public)
	mux.Handle("/docs", public)
	mux.Handle("/", auth.Middleware(verifier, protected))
	return mux
}

func principal(request *http.Request) domain.UserID {
	user, _ := auth.UserID(request.Context())
	return user
}

func pathID(request *http.Request) (int64, error) {
	id, err := strconv.ParseInt(request.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, domain.ErrValidation
	}
	return id, nil
}

func writeError(writer http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, booking.ErrUndecided):
	case errors.Is(err, domain.ErrValidation), errors.Is(err, domain.ErrConflict):
		status = http.StatusBadRequest
	case errors.Is(err, domain.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, domain.ErrNotFound):
		status = http.StatusNotFound
	}
	http.Error(writer, http.StatusText(status), status)
}
