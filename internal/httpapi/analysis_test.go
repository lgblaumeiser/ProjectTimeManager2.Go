package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestAnalysisOverlapInsideAndOutsidePeriod(t *testing.T) {
	handler := newHandler(t)
	alice := createActivity(t, handler, "alice")
	bob := createActivity(t, handler, "bob")
	create := func(user, day, start, end string, activity int64) int64 {
		t.Helper()
		body := fmt.Sprintf(`{"bookingday":%q,"starttime":%q,"endtime":%q,"activity":%d}`, day, start, end, activity)
		return createdID(t, request(handler, user, http.MethodPost, "/bookings", body))
	}
	create("alice", "2026-12-28", "08:00", "09:00", alice)
	first := create("alice", "2026-12-29", "08:00", "10:00", alice)
	second := create("alice", "2026-12-29", "09:00", "11:00", alice)
	create("bob", "2026-12-28", "08:00", "10:00", bob)
	create("bob", "2026-12-28", "09:00", "11:00", bob)
	for _, analyzer := range []string{"hours", "activities", "projects"} {
		t.Run(analyzer, func(t *testing.T) {
			path := "/analysis/" + analyzer + "?startdate=2026-12-28&enddate=2026-12-30"
			response := request(handler, "alice", http.MethodGet, path, "")
			expectStatus(t, response, http.StatusOK)
			if !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("content type: %q", response.Header().Get("Content-Type"))
			}
			var got [][]string
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := [][]string{{"Error", fmt.Sprintf("2026-12-29: Bookings %d and %d overlap.", first, second)}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			response = request(handler, "alice", http.MethodGet, "/analysis/"+analyzer+"?startdate=2026-12-28&enddate=2026-12-29", "")
			expectStatus(t, response, http.StatusOK)
			if strings.Contains(response.Body.String(), "Error") {
				t.Fatalf("outside or foreign overlap: %s", response.Body.String())
			}
		})
	}
}

func TestAnalysisHTTPValidationAndUndecided(t *testing.T) {
	handler := newHandler(t)
	path := "/analysis/hours?startdate=2026-12-29&enddate=2026-12-30"
	expectStatus(t, request(handler, "", http.MethodGet, path, ""), http.StatusUnauthorized)
	for _, invalid := range []string{
		"/analysis/unknown?startdate=2026-12-29&enddate=2026-12-30",
		"/analysis/hours?enddate=2026-12-30",
		"/analysis/hours?startdate=bad&enddate=2026-12-30",
		"/analysis/hours?startdate=2026-12-29&enddate=2026-12-29",
		"/analysis/hours?startdate=2026-12-29&enddate=bad",
		"/analysis/hours?startdate=2026-12-29&startdate=2026-12-28&enddate=2026-12-30",
		"/analysis/hours?startdate=2026-12-29&enddate=",
	} {
		expectStatus(t, request(handler, "alice", http.MethodGet, invalid, ""), http.StatusBadRequest)
	}
	for _, undecided := range []string{path, "/analysis/hours?startdate=2026-12-29"} {
		response := request(handler, "alice", http.MethodGet, undecided, "")
		expectStatus(t, response, http.StatusInternalServerError)
		if strings.Contains(response.Body.String(), "decided") {
			t.Fatalf("internal detail leaked: %s", response.Body.String())
		}
	}
}

func TestAnalysisHTTPTablesAndOpenBooking(t *testing.T) {
	handler := newHandler(t)
	activity := createActivity(t, handler, "alice")
	create := func(body string) {
		t.Helper()
		createdID(t, request(handler, "alice", http.MethodPost, "/bookings", fmt.Sprintf(body, activity)))
	}
	create(`{"bookingday":"2026-12-29","starttime":"23:00","endtime":"24:00","activity":%d,"comment":"late"}`)
	create(`{"bookingday":"2026-12-30","starttime":"08:00","activity":%d,"comment":"open"}`)
	for _, test := range []struct {
		analyzer string
		want     [][]string
	}{
		{"hours", [][]string{{"Date", "Start", "End", "Presence", "Work time", "Break", "Total work time", "Total overtime", "Note"}, {"2026-12-29", "23:00", "24:00", "01:00", "01:00", "00:00", "01:00", "-07:00", ""}}},
		{"activities", [][]string{{"Name", "ID", "Duration", "Share", "Comment"}, {"Work", "A", "01:00", "100.00%", "late"}, {"Total", "", "01:00", "100.00%", ""}}},
		{"projects", [][]string{{"Name", "ID", "Duration", "Share", "Comment"}, {"Project", "P", "01:00", "100.00%", "late"}, {"Total", "", "01:00", "100.00%", ""}}},
	} {
		t.Run(test.analyzer, func(t *testing.T) {
			response := request(handler, "alice", http.MethodGet, "/analysis/"+test.analyzer+"?startdate=2026-12-29&enddate=2026-12-30", "")
			expectStatus(t, response, http.StatusOK)
			var got [][]string
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %v, %v; want %v", got, err, test.want)
			}
		})
	}
	response := request(handler, "alice", http.MethodGet, "/analysis/hours?startdate=2026-12-30&enddate=2026-12-31", "")
	expectStatus(t, response, http.StatusOK)
	var got [][]string
	want := [][]string{{"Date", "Start", "End", "Presence", "Work time", "Break", "Total work time", "Total overtime", "Note"}, {"2026-12-30", "08:00", "", "", "", "", "", "", "Open booking"}}
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("open hours: got %v, %v; want %v", got, err, want)
	}
	for _, analyzer := range []string{"activities", "projects"} {
		expectStatus(t, request(handler, "alice", http.MethodGet, "/analysis/"+analyzer+"?startdate=2026-12-30&enddate=2026-12-31", ""), http.StatusInternalServerError)
	}
}
