package httpapi

import (
	"net/http"
	"time"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type bookingResponse struct {
	ID       int64   `json:"id"`
	Day      string  `json:"bookingday"`
	Start    string  `json:"starttime"`
	End      *string `json:"endtime,omitempty"`
	Activity int64   `json:"activity"`
	Comment  string  `json:"comment"`
}

func bookingJSON(value domain.Booking) bookingResponse {
	var end *string
	if value.End != nil {
		text := value.End.String()
		end = &text
	}
	return bookingResponse{value.ID, string(value.Day), value.Start.String(), end, value.ActivityID, value.Comment}
}

func bookingList(values []domain.Booking) []bookingResponse {
	result := make([]bookingResponse, 0, len(values))
	for _, value := range values {
		result = append(result, bookingJSON(value))
	}
	return result
}

func (api *router) listBookings(writer http.ResponseWriter, request *http.Request) {
	dayText, _, err := queryValue(request, "day", true)
	if err != nil {
		writeError(writer, err)
		return
	}
	day, err := domain.ParseDate(dayText)
	if err != nil {
		writeError(writer, err)
		return
	}
	untilText, present, err := queryValue(request, "until", false)
	if err != nil {
		writeError(writer, err)
		return
	}
	var values []domain.Booking
	if present {
		until, parseErr := domain.ParseDate(untilText)
		if parseErr != nil || until <= day {
			writeError(writer, domain.ErrValidation)
			return
		}
		values, err = api.bookings.List(request.Context(), principal(request), day, until)
	} else {
		values, err = api.bookings.ListOnDay(request.Context(), principal(request), day)
	}
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, bookingList(values))
}

func (api *router) getBooking(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.bookings.Get(request.Context(), principal(request), id)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, bookingJSON(value))
}

func bookingPatch(request *http.Request, create bool) (domain.BookingPatch, error) {
	var patch domain.BookingPatch
	fields, err := decodeObject(request, create, "bookingday", "starttime", "endtime", "activity", "comment")
	if err != nil || len(fields) == 0 {
		return patch, domain.ErrValidation
	}
	day, present, err := field[string](fields, "bookingday", create)
	if err != nil {
		return patch, err
	}
	if present {
		patch.Day.Set = true
		patch.Day.Value, err = domain.ParseDate(day)
		if err != nil {
			return patch, err
		}
	}
	start, present, err := field[string](fields, "starttime", create)
	if err != nil {
		return patch, err
	}
	if present {
		patch.Start.Set = true
		patch.Start.Value, err = domain.ParseTime(start, false)
		if err != nil {
			return patch, err
		}
	}
	end, present, err := field[string](fields, "endtime", false)
	if err != nil {
		return patch, err
	}
	if present {
		value, parseErr := domain.ParseTime(end, true)
		if parseErr != nil {
			return patch, parseErr
		}
		patch.End.Set = true
		patch.End.Value = &value
	}
	patch.ActivityID.Value, patch.ActivityID.Set, err = field[int64](fields, "activity", create)
	if err != nil {
		return patch, err
	}
	patch.Comment.Value, patch.Comment.Set, err = field[string](fields, "comment", false)
	return patch, err
}

func (api *router) createBooking(writer http.ResponseWriter, request *http.Request) {
	patch, err := bookingPatch(request, true)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.bookings.Create(request.Context(), principal(request), domain.Booking{Day: patch.Day.Value, Start: patch.Start.Value, End: patch.End.Value, ActivityID: patch.ActivityID.Value, Comment: patch.Comment.Value})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, bookingJSON(value))
}

func (api *router) changeBooking(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err != nil {
		writeError(writer, err)
		return
	}
	patch, err := bookingPatch(request, false)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.bookings.Change(request.Context(), principal(request), id, patch)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, bookingJSON(value))
}

func (api *router) deleteBooking(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err == nil {
		err = api.bookings.Delete(request.Context(), principal(request), id)
	}
	if err != nil {
		writeError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (api *router) addBreak(writer http.ResponseWriter, request *http.Request) {
	fields, err := decodeObject(request, true, "breakday", "breakstart", "breaklength")
	if err != nil {
		writeError(writer, err)
		return
	}
	dayText, present, err := field[string](fields, "breakday", false)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !present {
		dayText = time.Now().Format("2006-01-02")
	}
	day, err := domain.ParseDate(dayText)
	if err != nil {
		writeError(writer, err)
		return
	}
	startText, _, err := field[string](fields, "breakstart", true)
	if err != nil {
		writeError(writer, err)
		return
	}
	start, err := domain.ParseTime(startText, false)
	if err != nil {
		writeError(writer, err)
		return
	}
	length, present, err := field[int32](fields, "breaklength", false)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !present {
		length = 30
	}
	values, err := api.bookings.AddBreak(request.Context(), principal(request), domain.Break{Day: day, Start: start, Length: int(length)})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, bookingList(values))
}
