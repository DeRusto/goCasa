package web

import "testing"

func TestCalendarSummaryNamesShownStateAndDefaultMembers(t *testing.T) {
	t.Parallel()
	members := []Member{{ID: 1, Name: "Brandon"}, {ID: 2, Name: "Maggie"}, {ID: 3, Name: "Gone", Archived: true}}
	tests := []struct {
		name string
		cal  GoogleCalendar
		want string
	}{
		{"shown with Members", GoogleCalendar{Enabled: true, Members: map[int64]bool{2: true, 1: true}}, "Shown · Brandon, Maggie"},
		{"hidden, no one", GoogleCalendar{}, "Hidden · no Members"},
		{"archived Members left out", GoogleCalendar{Enabled: true, Members: map[int64]bool{3: true}}, "Shown · no Members"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := calendarSummary(tt.cal, members); got != tt.want {
				t.Fatalf("calendarSummary = %q, want %q", got, tt.want)
			}
		})
	}
}
