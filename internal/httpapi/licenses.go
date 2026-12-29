package httpapi

import (
	_ "embed"
	"net/http"
)

//go:embed notices.txt
var notices string

func licenses(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = writer.Write([]byte(notices))
}
