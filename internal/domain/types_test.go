package domain_test

import (
	"errors"
	"testing"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

func TestValidationErrorKind(t *testing.T) {
	_, err := domain.ParseTime("24:01", true)
	var kind domain.ErrorKind
	if !errors.Is(err, domain.ErrValidation) || !errors.As(err, &kind) || kind != domain.ErrValidation {
		t.Fatalf("validation error = %v, kind = %v", err, kind)
	}
}

func TestTimeBounds(t *testing.T) {
	tests := []struct {
		value string
		end   bool
		want  domain.MinuteOfDay
		valid bool
	}{
		{"00:00", false, 0, true},
		{"23:59", false, 1439, true},
		{"24:00", true, 1440, true},
		{"24:00", false, 0, false},
		{"24:01", true, 0, false},
		{"25:00", true, 0, false},
		{"1:00", false, 0, false},
		{"12:60", true, 0, false},
	}
	for _, test := range tests {
		t.Run(test.value+map[bool]string{true: "/end", false: "/start"}[test.end], func(t *testing.T) {
			got, err := domain.ParseTime(test.value, test.end)
			if (err == nil) != test.valid || (err == nil && got != test.want) {
				t.Fatalf("ParseTime(%q, %t) = %d, %v; want %d, valid %t", test.value, test.end, got, err, test.want, test.valid)
			}
			if err == nil && got.String() != test.value {
				t.Fatalf("time round trip = %q, want %q", got.String(), test.value)
			}
		})
	}
}
