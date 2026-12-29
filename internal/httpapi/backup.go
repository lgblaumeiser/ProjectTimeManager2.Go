package httpapi

import (
	"io"
	"net/http"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

const maxBackupBody = 16 * 1024 * 1024

var backupRequests = make(chan struct{}, 1)

func limitBackupRequests(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if request.Context().Err() != nil {
			http.Error(writer, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		select {
		case backupRequests <- struct{}{}:
			defer func() { <-backupRequests }()
			if request.Context().Err() != nil {
				http.Error(writer, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
				return
			}
		case <-request.Context().Done():
			http.Error(writer, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		next(writer, request)
	}
}

func (api *router) exportBackup(writer http.ResponseWriter, request *http.Request) {
	archive, err := api.backup.Export(request.Context(), principal(request))
	if err != nil {
		http.Error(writer, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "application/zip")
	writer.Header().Set("Content-Disposition", `attachment; filename="backup.zip"`)
	_, _ = writer.Write(archive)
}

func (api *router) restoreBackup(writer http.ResponseWriter, request *http.Request) {
	archive, err := io.ReadAll(io.LimitReader(request.Body, maxBackupBody+1))
	if err != nil || len(archive) > maxBackupBody {
		writeError(writer, domain.ErrValidation)
		return
	}
	if err = api.backup.Restore(request.Context(), principal(request), archive); err != nil {
		writeError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
