package domain

import (
	"fmt"
	"time"
)

type UserID string

type MinuteOfDay int

type Date string

func ParseDate(value string) (Date, error) {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil || parsed.Format("2006-01-02") != value {
		return "", fmt.Errorf("%w: invalid date %q", ErrValidation, value)
	}
	return Date(value), nil
}

func (minute MinuteOfDay) String() string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}

func (minute MinuteOfDay) ValidStart() bool { return minute >= 0 && minute < 1440 }
func (minute MinuteOfDay) ValidEnd() bool   { return minute >= 0 && minute <= 1440 }

type Activity struct {
	ID           int64
	ProjectName  string
	ActivityName string
	ProjectID    string
	ActivityID   string
	Hidden       bool
}

type Booking struct {
	ID         int64
	Day        Date
	Start      MinuteOfDay
	End        *MinuteOfDay
	ActivityID int64
	Comment    string
}

type Break struct {
	Day    Date
	Start  MinuteOfDay
	Length int
}

type Optional[T any] struct {
	Set   bool
	Value T
}

type ActivityPatch struct {
	ProjectName  Optional[string]
	ActivityName Optional[string]
	ProjectID    Optional[string]
	ActivityID   Optional[string]
	Hidden       Optional[bool]
}

type BookingPatch struct {
	Day        Optional[Date]
	Start      Optional[MinuteOfDay]
	End        Optional[*MinuteOfDay]
	ActivityID Optional[int64]
	Comment    Optional[string]
}

func ParseTime(value string, end bool) (MinuteOfDay, error) {
	if len(value) != 5 || value[2] != ':' || value[0] < '0' || value[0] > '9' || value[1] < '0' || value[1] > '9' || value[3] < '0' || value[3] > '9' || value[4] < '0' || value[4] > '9' {
		return 0, fmt.Errorf("%w: invalid time %q", ErrValidation, value)
	}
	hours := int(value[0]-'0')*10 + int(value[1]-'0')
	minutes := int(value[3]-'0')*10 + int(value[4]-'0')
	if minutes > 59 || hours > 24 || (hours == 24 && (!end || minutes != 0)) {
		return 0, fmt.Errorf("%w: invalid time %q", ErrValidation, value)
	}
	return MinuteOfDay(hours*60 + minutes), nil
}
