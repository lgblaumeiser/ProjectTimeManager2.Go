package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type identityKey struct{}

func Middleware(verifier Verifier, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		headers := request.Header.Values("Authorization")
		if len(headers) != 1 {
			unauthorized(writer)
			return
		}
		parts := strings.Fields(headers[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			unauthorized(writer)
			return
		}
		user, err := verifier.Verify(request.Context(), parts[1])
		if err != nil || user == "" {
			unauthorized(writer)
			return
		}
		ctx := context.WithValue(request.Context(), identityKey{}, user)
		next.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func UserID(ctx context.Context) (domain.UserID, bool) {
	user, ok := ctx.Value(identityKey{}).(domain.UserID)
	return user, ok && user != ""
}

func unauthorized(writer http.ResponseWriter) {
	writer.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(writer, "Unauthorized", http.StatusUnauthorized)
}
