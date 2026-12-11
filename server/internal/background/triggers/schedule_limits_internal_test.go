package triggers

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequireCronIntervalRefusesSchedulesUnderTheMinimum(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		schedule string
	}{
		{name: "every minute", schedule: "* * * * *"},
		{name: "step of one", schedule: "*/1 * * * *"},
		{name: "step of two", schedule: "*/2 * * * *"},
		{name: "step of four", schedule: "*/4 * * * *"},
		{name: "two close minutes every hour", schedule: "0,2 * * * *"},
		{name: "two close minutes once a day", schedule: "0,4 9 * * *"},
		{name: "two close minutes once a year", schedule: "0,2 9 1 1 *"},
		{name: "one close pair among wide gaps", schedule: "0,10,20,30,40,50,52 * * * *"},
		{name: "minutes that wrap into the next hour", schedule: "0,58 * * * *"},
		{name: "minutes that wrap into an adjacent hour", schedule: "0,57 9,10 * * *"},
		{name: "minutes that wrap past midnight", schedule: "0,58 0,23 * * *"},
		{name: "minutes that wrap past midnight on consecutive weekdays", schedule: "0,58 0,23 * * MON-TUE"},
		{name: "minutes that wrap past midnight at a month boundary", schedule: "0,58 0,23 1,31 * *"},
		{name: "minutes that wrap past midnight at the end of a common February", schedule: "0,58 0,23 1,28 2,3 *"},
		{name: "minutes that wrap past midnight on dates and weekdays that both match", schedule: "0,58 0,23 1,2 * MON-TUE"},
		{name: "minute range", schedule: "0-3 * * * *"},
		{name: "constant delay of one minute", schedule: "@every 1m"},
		{name: "constant delay just under the minimum", schedule: "@every 4m59s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := requireCronInterval(tc.schedule)
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "5m0s")
		})
	}
}

func TestRequireCronIntervalAcceptsSchedulesAtOrAboveTheMinimum(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		schedule string
	}{
		{name: "every five minutes", schedule: "*/5 * * * *"},
		{name: "every fifteen minutes", schedule: "*/15 * * * *"},
		{name: "hourly", schedule: "0 * * * *"},
		{name: "hourly late in the hour", schedule: "58 * * * *"},
		{name: "hourly descriptor", schedule: "@hourly"},
		{name: "twice a day", schedule: "0,30 9 * * *"},
		{name: "minutes that wrap into a non-adjacent hour", schedule: "0,57 9,11 * * *"},
		{name: "minutes that wrap past midnight on one weekday", schedule: "0,58 0,23 * * MON"},
		{name: "minutes that wrap past midnight on one day of the month", schedule: "0,58 0,23 1 * *"},
		{name: "minutes that wrap past midnight on alternate weekdays", schedule: "0,58 0,23 * * MON,WED,FRI"},
		{name: "minutes that wrap past midnight when both day fields must match", schedule: "0,58 0,23 1 * MON"},
		{name: "hourly on one weekday", schedule: "0 * * * MON"},
		{name: "minutes five apart across the hour", schedule: "0,55 * * * *"},
		{name: "weekdays", schedule: "0 9 * * 1-5"},
		{name: "yearly", schedule: "0 0 1 1 *"},
		{name: "constant delay at the minimum", schedule: "@every 5m"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, requireCronInterval(tc.schedule))
		})
	}
}

func TestRequireCronIntervalRefusesUnparseableSchedules(t *testing.T) {
	t.Parallel()

	require.ErrorIs(t, requireCronInterval("not a schedule"), ErrBadRequest)
}
