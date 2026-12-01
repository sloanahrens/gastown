package metrics

import (
	"reflect"
	"testing"
)

func TestUnderEstimate(t *testing.T) {
	t.Parallel()
	row := func(minutes string) Row { return Row{"sp_minutes": minutes} }
	tests := []struct {
		name  string
		rows  []Row
		bound float64
		want  []Row
	}{
		{"below the bound is kept", []Row{row("9.9")}, 10, []Row{row("9.9")}},
		{"equal to the bound is dropped", []Row{row("10")}, 10, nil},
		{"above the bound is dropped", []Row{row("10.1")}, 10, nil},
		{"an empty sp_minutes is dropped under a bound", []Row{row("")}, 10, nil},
		{"an unparsable sp_minutes is dropped under a bound", []Row{row("soon")}, 10, nil},
		{"a zero bound keeps every row, empty and unparsable included", []Row{row("9"), row(""), row("soon"), row("99")}, 0, []Row{row("9"), row(""), row("soon"), row("99")}},
		{"a kept row carries its other cells", []Row{{"sp_minutes": "9", "bead": "gt-a"}}, 10, []Row{{"sp_minutes": "9", "bead": "gt-a"}}},
		{"the kept rows keep their order", []Row{row("9"), row("11"), row("2")}, 10, []Row{row("9"), row("2")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := underEstimate(tt.rows, tt.bound); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("underEstimate(%v, %v) = %v, want %v", tt.rows, tt.bound, got, tt.want)
			}
		})
	}
}
