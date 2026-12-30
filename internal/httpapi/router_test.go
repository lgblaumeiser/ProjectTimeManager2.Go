package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/activity"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/backup"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/booking"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/httpapi"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/sqlite"
)

type testVerifier struct{}

func (testVerifier) Verify(_ context.Context, token string) (domain.UserID, error) {
	if token != "alice" && token != "bob" && token != "carol" {
		return "", errors.New("invalid token")
	}
	return domain.UserID(token), nil
}

func newHandler(t *testing.T) http.Handler {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.(interface{ Close() error }).Close() })
	return httpapi.NewRouter(testVerifier{}, activity.New(store), booking.New(store), analysis.New(store), backup.New(store))
}

func TestDocsPublicAndNoSeparateAssets(t *testing.T) {
	handler := newHandler(t)
	response := request(handler, "", "GET", "/docs", "")
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") || !strings.Contains(response.Body.String(), "Project Time Manager API") {
		t.Fatalf("documentation response: status=%d type=%q", response.Code, response.Header().Get("Content-Type"))
	}
	if got := request(handler, "", "POST", "/docs", "").Code; got != http.StatusMethodNotAllowed {
		t.Errorf("POST /docs = %d, want 405", got)
	}
	if got := request(handler, "", "GET", "/activities", "").Code; got != http.StatusUnauthorized {
		t.Errorf("unauthenticated activities = %d, want 401", got)
	}
	for _, path := range []string{"/openapi.yaml", "/openapi.json", "/swagger.json", "/swagger-ui.css", "/docs/swagger-ui-bundle.js"} {
		if got := request(handler, "alice", "GET", path, "").Code; got != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, got)
		}
	}
}

func TestSwaggerLicensePublic(t *testing.T) {
	response := request(newHandler(t), "", "GET", "/licenses", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "swagger-ui-dist 5.17.14/LICENSE") || !strings.Contains(response.Body.String(), "swagger-ui-dist 5.17.14/NOTICE") {
		t.Fatal("Swagger UI license or notice missing")
	}
}

type notifyingReader struct {
	reader  io.Reader
	started chan struct{}
	once    sync.Once
}

func (reader *notifyingReader) Read(buffer []byte) (int, error) {
	reader.once.Do(func() { close(reader.started) })
	return reader.reader.Read(buffer)
}

func TestBackupRequestsWaitBeforeReadingAndHonorCancellation(t *testing.T) {
	handler := newHandler(t)
	pipeReader, pipeWriter := io.Pipe()
	defer pipeWriter.Close()
	firstBody := &notifyingReader{reader: pipeReader, started: make(chan struct{})}
	first := httptest.NewRequest(http.MethodPut, "/backup", firstBody)
	first.Header.Set("Authorization", "Bearer alice")
	first.Header.Set("Content-Type", "application/zip")
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		handler.ServeHTTP(httptest.NewRecorder(), first)
	}()
	defer func() { _ = pipeWriter.Close(); <-firstDone }()
	<-firstBody.started

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	secondBody := &notifyingReader{reader: strings.NewReader("invalid"), started: make(chan struct{})}
	second := httptest.NewRequest(http.MethodPut, "/backup", secondBody).WithContext(ctx)
	second.Header.Set("Authorization", "Bearer alice")
	second.Header.Set("Content-Type", "application/zip")
	response := httptest.NewRecorder()
	secondDone := make(chan struct{})
	go func() { defer close(secondDone); handler.ServeHTTP(response, second) }()
	select {
	case <-secondBody.started:
		t.Fatal("second backup read its body while another backup was active")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("canceled backup remained blocked")
	}
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("canceled backup status = %d, want 503", response.Code)
	}
}

type blockingResponseWriter struct {
	*httptest.ResponseRecorder
	started chan struct{}
	release chan struct{}
}

func (writer *blockingResponseWriter) Write(data []byte) (int, error) {
	close(writer.started)
	<-writer.release
	return writer.ResponseRecorder.Write(data)
}

func TestBackupRequestHoldsLimitUntilResponseWriteCompletes(t *testing.T) {
	handler := newHandler(t)
	response := &blockingResponseWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
	first := httptest.NewRequest(http.MethodGet, "/backup", nil)
	first.Header.Set("Authorization", "Bearer alice")
	firstDone := make(chan struct{})
	go func() { defer close(firstDone); handler.ServeHTTP(response, first) }()
	defer func() { close(response.release); <-firstDone }()
	select {
	case <-response.started:
	case <-time.After(5 * time.Second):
		t.Fatal("export did not reach response write")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := &notifyingReader{reader: strings.NewReader("invalid"), started: make(chan struct{})}
	second := httptest.NewRequest(http.MethodPut, "/backup", body).WithContext(ctx)
	second.Header.Set("Authorization", "Bearer alice")
	second.Header.Set("Content-Type", "application/zip")
	secondDone := make(chan struct{})
	go func() { defer close(secondDone); handler.ServeHTTP(httptest.NewRecorder(), second) }()
	select {
	case <-body.started:
		t.Fatal("upload began while export response was still being written")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-secondDone:
	case <-time.After(time.Second):
		t.Fatal("canceled upload remained blocked")
	}
}

func request(handler http.Handler, user, method, path, body string) *httptest.ResponseRecorder {
	return requestBytes(handler, user, method, path, []byte(body))
}

func requestBytes(handler http.Handler, user, method, path string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+user)
	}
	if method == http.MethodPut && path == "/backup" {
		req.Header.Set("Content-Type", "application/zip")
	} else if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

func expectStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d, want %d; body %q", response.Code, status, response.Body.String())
	}
	if status == http.StatusBadRequest && !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("bad-request content type: %q", response.Header().Get("Content-Type"))
	}
}

func createdID(t *testing.T, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	expectStatus(t, response, http.StatusCreated)
	if !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("content type: %q", response.Header().Get("Content-Type"))
	}
	var result struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.ID <= 0 {
		t.Fatalf("created response %q: %v", response.Body.String(), err)
	}
	return result.ID
}

func createActivity(t *testing.T, handler http.Handler, user string) int64 {
	t.Helper()
	return createdID(t, request(handler, user, "POST", "/activities", `{"projectName":"Project","activityName":"Work","projectId":"P","activityId":"A"}`))
}

func TestActivityAndBookingContract(t *testing.T) {
	handler := newHandler(t)
	expectStatus(t, request(handler, "", "GET", "/activities", ""), 401)
	expectStatus(t, request(handler, "invalid", "GET", "/bookings?day=2026-12-29", ""), 401)
	alice := createActivity(t, handler, "alice")
	bob := createActivity(t, handler, "bob")
	alicePath := fmt.Sprintf("/activities/%d", alice)
	bobPath := fmt.Sprintf("/activities/%d", bob)
	expectStatus(t, request(handler, "alice", "GET", bobPath, ""), 403)
	expectStatus(t, request(handler, "alice", "PATCH", bobPath, `{"hidden":true}`), 403)
	expectStatus(t, request(handler, "alice", "DELETE", bobPath, ""), 403)
	expectStatus(t, request(handler, "alice", "GET", "/activities/999999", ""), 404)
	expectStatus(t, request(handler, "alice", "GET", "/activities/not-a-number", ""), 400)
	expectStatus(t, request(handler, "alice", "PATCH", alicePath, `{"hidden":true}`), 200)
	visible := request(handler, "alice", "GET", "/activities", "")
	expectStatus(t, visible, 200)
	if strings.TrimSpace(visible.Body.String()) != "[]" {
		t.Fatalf("hidden activity visible: %s", visible.Body.String())
	}
	all := request(handler, "alice", "GET", "/activities?hidden=true", "")
	expectStatus(t, all, 200)
	if !strings.Contains(all.Body.String(), `"hidden":true`) || strings.Contains(all.Body.String(), fmt.Sprintf(`"id":%d`, bob)) {
		t.Fatalf("hidden/user filtering: %s", all.Body.String())
	}
	for _, query := range []string{"?hidden=yes", "?hidden=", "?hidden=true&hidden=false"} {
		expectStatus(t, request(handler, "alice", "GET", "/activities"+query, ""), 400)
	}
	bookingBody := fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"23:00","endtime":"24:00","activity":%d,"comment":"late"}`, alice)
	bookingID := createdID(t, request(handler, "alice", "POST", "/bookings", bookingBody))
	bookingPath := fmt.Sprintf("/bookings/%d", bookingID)
	get := request(handler, "alice", "GET", bookingPath, "")
	expectStatus(t, get, 200)
	if !strings.Contains(get.Body.String(), `"endtime":"24:00"`) {
		t.Fatalf("24:00 lost: %s", get.Body.String())
	}
	expectStatus(t, request(handler, "bob", "GET", bookingPath, ""), 403)
	expectStatus(t, request(handler, "bob", "PATCH", bookingPath, `{"comment":"x"}`), 403)
	expectStatus(t, request(handler, "bob", "DELETE", bookingPath, ""), 403)
	expectStatus(t, request(handler, "alice", "DELETE", alicePath, ""), 400)
	expectStatus(t, request(handler, "alice", "PATCH", bookingPath, `{"comment":"","starttime":"22:00"}`), 200)
	list := request(handler, "alice", "GET", "/bookings?day=2026-12-29&until=2026-12-30", "")
	expectStatus(t, list, 200)
	if !strings.Contains(list.Body.String(), `"starttime":"22:00"`) {
		t.Fatalf("range: %s", list.Body.String())
	}
	empty := request(handler, "alice", "GET", "/bookings?day=2026-12-28&until=2026-12-29", "")
	expectStatus(t, empty, 200)
	if strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("exclusive end: %s", empty.Body.String())
	}
	for _, path := range []string{"/bookings", "/bookings?day=2026-02-30", "/bookings?day=2026-12-29&until=2026-12-29", "/bookings?day=2026-12-29&until=bad", "/bookings/0", "/bookings/abc"} {
		expectStatus(t, request(handler, "alice", "GET", path, ""), 400)
	}
	expectStatus(t, request(handler, "alice", "DELETE", bookingPath, ""), 204)
	expectStatus(t, request(handler, "alice", "GET", bookingPath, ""), 404)
	expectStatus(t, request(handler, "alice", "DELETE", alicePath, ""), 204)
}

func TestStrictJSON(t *testing.T) {
	handler := newHandler(t)
	activityID := createActivity(t, handler, "alice")
	activityPath := fmt.Sprintf("/activities/%d", activityID)
	for _, body := range []string{`{}`, `null`, `{"projectName":null,"activityName":"x","projectId":"p","activityId":"a"}`, `{"projectName":"x"} {}`, `[]`} {
		expectStatus(t, request(handler, "alice", "POST", "/activities", body), 400)
	}
	for _, body := range []string{`{}`, `null`, `{"hidden":null}`, `{"hidden":"false"}`, `{"unknown":true}`, `{"hidden":false} {}`} {
		expectStatus(t, request(handler, "alice", "PATCH", activityPath, body), 400)
	}
	for _, body := range []string{`{}`, `{"bookingday":null,"starttime":"09:00","activity":1}`, `{"bookingday":"2026-12-29","starttime":"24:00","activity":1}`, `{"bookingday":"2026-12-29","starttime":"09:00","activity":1,"endtime":null}`, `{"bookingday":"2026-12-29","starttime":"09:00","activity":1,"comment":null}`} {
		expectStatus(t, request(handler, "alice", "POST", "/bookings", body), 400)
	}
	bookingID := createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"09:00","activity":%d}`, activityID)))
	path := fmt.Sprintf("/bookings/%d", bookingID)
	for _, body := range []string{`{}`, `{"endtime":null}`, `{"comment":null}`, `{"activity":null}`, `{"bookingday":"bad"}`, `{"extra":1}`} {
		expectStatus(t, request(handler, "alice", "PATCH", path, body), 400)
	}
	expectStatus(t, request(handler, "alice", "PATCH", path, `{"endtime":"10:00","comment":""}`), 200)
	expectStatus(t, request(handler, "alice", "POST", "/activities", strings.Repeat("x", 2*1024*1024)), 400)
}

func TestOpenAPIAdditionalProperties(t *testing.T) {
	t.Run("activity", func(t *testing.T) {
		handler := newHandler(t)
		body := `{"projectName":"p","activityName":"a","projectId":"p","activityId":"a","hidden":true,"extra":null}`
		response := request(handler, "alice", "POST", "/activities", body)
		id := createdID(t, response)
		if !strings.Contains(response.Body.String(), `"hidden":false`) || strings.Contains(response.Body.String(), `"extra"`) {
			t.Fatalf("additional fields were not ignored: %s", response.Body.String())
		}
		expectStatus(t, request(handler, "alice", "PATCH", fmt.Sprintf("/activities/%d", id), `{"extra":1}`), 400)
		for _, invalid := range []string{
			`{"activityName":"a","projectId":"p","activityId":"a","extra":1}`,
			`{"projectName":null,"activityName":"a","projectId":"p","activityId":"a","extra":1}`,
			`{"projectName":"p","projectName":"other","activityName":"a","projectId":"p","activityId":"a","extra":1}`,
		} {
			expectStatus(t, request(handler, "alice", "POST", "/activities", invalid), 400)
		}
	})
	t.Run("booking", func(t *testing.T) {
		handler := newHandler(t)
		activityID := createActivity(t, handler, "alice")
		body := fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"09:00","endtime":"12:00","activity":%d,"extra":{"nested":null}}`, activityID)
		response := request(handler, "alice", "POST", "/bookings", body)
		id := createdID(t, response)
		if strings.Contains(response.Body.String(), `"extra"`) {
			t.Fatalf("additional field returned: %s", response.Body.String())
		}
		expectStatus(t, request(handler, "alice", "PATCH", fmt.Sprintf("/bookings/%d", id), `{"extra":1}`), 400)
		for _, invalid := range []string{
			fmt.Sprintf(`{"starttime":"09:00","activity":%d,"extra":1}`, activityID),
			fmt.Sprintf(`{"bookingday":null,"starttime":"09:00","activity":%d,"extra":1}`, activityID),
			fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"09:00","starttime":"10:00","activity":%d,"extra":1}`, activityID),
		} {
			expectStatus(t, request(handler, "alice", "POST", "/bookings", invalid), 400)
		}
	})
	t.Run("break", func(t *testing.T) {
		handler := newHandler(t)
		activityID := createActivity(t, handler, "alice")
		createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"09:00","endtime":"12:00","activity":%d}`, activityID)))
		response := request(handler, "alice", "PUT", "/bookings", `{"breakday":"2026-12-29","breakstart":"10:00","breaklength":30,"extra":null}`)
		expectStatus(t, response, 201)
		if !strings.Contains(response.Body.String(), `"starttime":"10:30"`) {
			t.Fatalf("break not applied: %s", response.Body.String())
		}
		for _, invalid := range []string{
			`{"extra":1}`,
			`{"breakstart":null,"extra":1}`,
			`{"breakstart":"10:00","breakstart":"11:00","extra":1}`,
		} {
			expectStatus(t, request(handler, "alice", "PUT", "/bookings", invalid), 400)
		}
	})
}

func TestLicensesUnsupportedMethodWithoutAuthentication(t *testing.T) {
	response := request(newHandler(t), "", "POST", "/licenses", "")
	expectStatus(t, response, http.StatusMethodNotAllowed)
	if response.Header().Get("Allow") != "GET, HEAD" && response.Header().Get("Allow") != "GET" {
		t.Fatalf("Allow = %q, want GET (and optionally HEAD)", response.Header().Get("Allow"))
	}
}

func TestBookingsLastValidDay(t *testing.T) {
	handler := newHandler(t)
	alice := createActivity(t, handler, "alice")
	bob := createActivity(t, handler, "bob")
	createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"9999-12-30","starttime":"09:00","endtime":"10:00","activity":%d}`, alice)))
	aliceBooking := createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"9999-12-31","starttime":"09:00","endtime":"10:00","activity":%d}`, alice)))
	bobBooking := createdID(t, request(handler, "bob", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"9999-12-31","starttime":"09:00","endtime":"10:00","activity":%d}`, bob)))
	response := request(handler, "alice", "GET", "/bookings?day=9999-12-31", "")
	expectStatus(t, response, 200)
	var values []struct {
		ID  int64  `json:"id"`
		Day string `json:"bookingday"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &values); err != nil || len(values) != 1 || values[0].ID != aliceBooking || values[0].Day != "9999-12-31" {
		t.Fatalf("last-day bookings: %s (%v)", response.Body.String(), err)
	}
	response = request(handler, "bob", "GET", "/bookings?day=9999-12-31", "")
	expectStatus(t, response, 200)
	values = nil
	if err := json.Unmarshal(response.Body.Bytes(), &values); err != nil || len(values) != 1 || values[0].ID != bobBooking {
		t.Fatalf("bob's last-day bookings: %s (%v)", response.Body.String(), err)
	}
	response = request(handler, "carol", "GET", "/bookings?day=9999-12-31", "")
	expectStatus(t, response, 200)
	if strings.TrimSpace(response.Body.String()) != "[]" {
		t.Fatalf("other user's bookings leaked: %s", response.Body.String())
	}
	response = request(handler, "alice", "GET", "/bookings?day=9999-12-30&until=9999-12-31", "")
	expectStatus(t, response, 200)
	values = nil
	if err := json.Unmarshal(response.Body.Bytes(), &values); err != nil || len(values) != 1 || values[0].Day != "9999-12-30" {
		t.Fatalf("exclusive last-day boundary: %s (%v)", response.Body.String(), err)
	}
}

func TestBreakDefaultsAndUndecided(t *testing.T) {
	handler := newHandler(t)
	activityID := createActivity(t, handler, "alice")
	today := time.Now().Format("2006-01-02")
	createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":%q,"starttime":"09:00","endtime":"12:00","activity":%d}`, today, activityID)))
	response := request(handler, "alice", "PUT", "/bookings", `{"breakstart":"10:00"}`)
	expectStatus(t, response, 201)
	if !strings.Contains(response.Body.String(), `"endtime":"10:00"`) || !strings.Contains(response.Body.String(), `"starttime":"10:30"`) {
		t.Fatalf("break defaults: %s", response.Body.String())
	}
	for _, body := range []string{`{}`, `{"breakstart":null}`, `{"breakstart":"24:00"}`, `{"breakstart":"10:00","breakday":null}`, `{"breakstart":"10:00","breaklength":null}`} {
		expectStatus(t, request(handler, "alice", "PUT", "/bookings", body), 400)
	}
	for _, body := range []string{`{"breakstart":"10:00","breaklength":0}`, `{"breakstart":"23:30","breaklength":30}`, `{"breakstart":"20:00"}`} {
		response := request(handler, "alice", "PUT", "/bookings", body)
		expectStatus(t, response, 500)
		if strings.Contains(response.Body.String(), "undecided") {
			t.Fatalf("internal detail: %s", response.Body.String())
		}
	}
}

func TestBackupRoundTripAndIsolation(t *testing.T) {
	handler := newHandler(t)
	alice := createActivity(t, handler, "alice")
	createActivity(t, handler, "bob")
	createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"23:00","endtime":"24:00","activity":%d}`, alice)))
	expectStatus(t, request(handler, "alice", "PATCH", fmt.Sprintf("/activities/%d", alice), `{"hidden":true}`), 200)
	export := request(handler, "alice", "GET", "/backup", "")
	expectStatus(t, export, 200)
	if export.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("backup type: %s", export.Header().Get("Content-Type"))
	}
	expectStatus(t, request(handler, "", "GET", "/backup", ""), 401)
	expectStatus(t, requestBytes(handler, "carol", "PUT", "/backup", export.Body.Bytes()), 204)
	carol := request(handler, "carol", "GET", "/bookings?day=2026-12-29", "")
	expectStatus(t, carol, 200)
	if !strings.Contains(carol.Body.String(), `"endtime":"24:00"`) {
		t.Fatalf("restored booking: %s", carol.Body.String())
	}
	activities := request(handler, "carol", "GET", "/activities?hidden=true", "")
	if !strings.Contains(activities.Body.String(), `"hidden":true`) {
		t.Fatalf("restored activity: %s", activities.Body.String())
	}
	var restoredActivities []struct {
		ID int64 `json:"id"`
	}
	var restoredBookings []struct {
		Activity int64 `json:"activity"`
	}
	if err := json.Unmarshal(activities.Body.Bytes(), &restoredActivities); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(carol.Body.Bytes(), &restoredBookings); err != nil {
		t.Fatal(err)
	}
	if len(restoredActivities) != 1 || len(restoredBookings) != 1 || restoredBookings[0].Activity != restoredActivities[0].ID || restoredActivities[0].ID == alice {
		t.Fatalf("restored references: %s %s", activities.Body.String(), carol.Body.String())
	}
	expectStatus(t, requestBytes(handler, "alice", "PUT", "/backup", []byte("not a zip")), 400)
	expectStatus(t, requestBytes(handler, "alice", "PUT", "/backup", bytes.Repeat([]byte("x"), 16*1024*1024+1)), 400)
	stillThere := request(handler, "alice", "GET", "/bookings?day=2026-12-29", "")
	if !strings.Contains(stillThere.Body.String(), `"endtime":"24:00"`) {
		t.Fatalf("invalid restore changed data: %s", stillThere.Body.String())
	}
	expectStatus(t, requestBytes(handler, "alice", "PUT", "/backup", export.Body.Bytes()), 204)
	bob := request(handler, "bob", "GET", "/activities", "")
	if !strings.Contains(bob.Body.String(), `"projectName":"Project"`) {
		t.Fatalf("other user changed: %s", bob.Body.String())
	}
}

func TestLicensesPublic(t *testing.T) {
	response := request(newHandler(t), "", "GET", "/licenses", "")
	expectStatus(t, response, 200)
	if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") || response.Body.Len() == 0 {
		t.Fatalf("licenses response: %q %q", response.Header().Get("Content-Type"), response.Body.String())
	}
	for _, module := range []string{"github.com/go-jose/go-jose/v4", "github.com/ncruces/go-sqlite3", "github.com/ncruces/julianday", "github.com/tetratelabs/wazero", "golang.org/x/sys"} {
		if !strings.Contains(response.Body.String(), module) {
			t.Errorf("missing license attribution for %s", module)
		}
	}
	if !strings.Contains(response.Body.String(), "===== Go standard library/LICENSE =====\n\nCopyright 2009 The Go Authors") {
		t.Error("Go standard library license is missing or incorrect")
	}
}

type failingStore struct{}

func (failingStore) Read(context.Context, func(domain.Repository) error) error {
	return domain.ErrValidation
}
func (failingStore) WithinTx(context.Context, func(domain.Repository) error) error {
	return domain.ErrValidation
}

func TestBackupExportFailureIsInternal(t *testing.T) {
	store := failingStore{}
	handler := httpapi.NewRouter(testVerifier{}, activity.New(store), booking.New(store), analysis.New(store), backup.New(store))
	expectStatus(t, request(handler, "alice", "GET", "/backup", ""), 500)
}

func TestMalformedQueryEncoding(t *testing.T) {
	handler := newHandler(t)
	expectStatus(t, request(handler, "alice", "GET", "/activities?hidden=%zz", ""), 400)
	expectStatus(t, request(handler, "alice", "GET", "/bookings?day=2026-12-29&until=%zz", ""), 400)
}

func TestRequestContentTypes(t *testing.T) {
	handler := newHandler(t)
	for _, testcase := range []struct{ method, path, contentType, body string }{
		{"POST", "/activities", "text/plain", `{}`},
		{"PATCH", "/activities/1", "", `{}`},
		{"PUT", "/bookings", "application/zip", `{}`},
		{"PUT", "/backup", "application/json", `{}`},
	} {
		req := httptest.NewRequest(testcase.method, testcase.path, strings.NewReader(testcase.body))
		req.Header.Set("Authorization", "Bearer alice")
		if testcase.contentType != "" {
			req.Header.Set("Content-Type", testcase.contentType)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		expectStatus(t, response, http.StatusUnsupportedMediaType)
	}
	request := httptest.NewRequest("POST", "/activities", strings.NewReader(`{"projectName":"p","projectId":"p","activityName":"a","activityId":"a"}`))
	request.Header.Set("Authorization", "Bearer alice")
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	expectStatus(t, response, 201)
}

func TestJSONUnicodeAndDuplicateFields(t *testing.T) {
	handler := newHandler(t)
	for _, body := range []string{
		`{"projectName":"\ud800","projectId":"p","activityName":"a","activityId":"a"}`,
		`{"projectName":"\udc00","projectId":"p","activityName":"a","activityId":"a"}`,
		`{"projectName":"p","projectName":"other","projectId":"p","activityName":"a","activityId":"a"}`,
	} {
		expectStatus(t, request(handler, "alice", "POST", "/activities", body), 400)
	}
	response := request(handler, "alice", "POST", "/activities", `{"projectName":"\ud83d\ude00","projectId":"p","activityName":"a","activityId":"a"}`)
	expectStatus(t, response, 201)
}

func TestUndecidedBookingDoesNotChangeData(t *testing.T) {
	handler := newHandler(t)
	activityID := createActivity(t, handler, "alice")
	openID := createdID(t, request(handler, "alice", "POST", "/bookings", fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"10:00","activity":%d}`, activityID)))
	for _, body := range []string{
		fmt.Sprintf(`{"bookingday":"2026-12-29","starttime":"09:00","endtime":"11:00","activity":%d}`, activityID),
		fmt.Sprintf(`{"bookingday":"2026-12-30","starttime":"11:00","endtime":"10:00","activity":%d}`, activityID),
	} {
		response := request(handler, "alice", "POST", "/bookings", body)
		expectStatus(t, response, 500)
		if strings.Contains(response.Body.String(), "booking") {
			t.Fatalf("internal details exposed: %s", response.Body.String())
		}
	}
	response := request(handler, "alice", "PATCH", fmt.Sprintf("/bookings/%d", openID), `{"endtime":"09:00","comment":"must not persist"}`)
	expectStatus(t, response, 500)
	open := request(handler, "alice", "GET", fmt.Sprintf("/bookings/%d", openID), "")
	expectStatus(t, open, 200)
	if strings.Contains(open.Body.String(), `"endtime"`) || strings.Contains(open.Body.String(), "must not persist") {
		t.Fatalf("failed create changed open booking: %s", open.Body.String())
	}
	list := request(handler, "alice", "GET", "/bookings?day=2026-12-29", "")
	var bookings []json.RawMessage
	if err := json.Unmarshal(list.Body.Bytes(), &bookings); err != nil || len(bookings) != 1 {
		t.Fatalf("failed create changed bookings: %s (%v)", list.Body.String(), err)
	}
}

func TestConcurrentRequestsKeepUserIsolation(t *testing.T) {
	handler := newHandler(t)
	aliceID := createActivity(t, handler, "alice")
	bobID := createActivity(t, handler, "bob")
	var workers sync.WaitGroup
	failures := make(chan string, 16)
	for index := 0; index < 8; index++ {
		workers.Add(1)
		go func(index int) {
			defer workers.Done()
			user, ownID, foreignID := "alice", aliceID, bobID
			if index%2 != 0 {
				user, ownID, foreignID = "bob", bobID, aliceID
			}
			for iteration := 0; iteration < 10; iteration++ {
				own := request(handler, user, "GET", fmt.Sprintf("/activities/%d", ownID), "")
				foreign := request(handler, user, "GET", fmt.Sprintf("/activities/%d", foreignID), "")
				if own.Code != 200 || foreign.Code != 403 {
					failures <- fmt.Sprintf("%s: own=%d foreign=%d", user, own.Code, foreign.Code)
					return
				}
			}
		}(index)
	}
	workers.Wait()
	close(failures)
	for failure := range failures {
		t.Error(failure)
	}
	req := httptest.NewRequest("GET", fmt.Sprintf("/activities/%d", bobID), nil)
	req.Header.Set("Authorization", "Bearer alice")
	req.Header.Set("X-User-ID", "bob")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	expectStatus(t, response, 403)
}
