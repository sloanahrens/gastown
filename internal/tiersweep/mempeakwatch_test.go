package tiersweep

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

var errFirstRead, errTickRead, errStopRead = errors.New("first read failed"), errors.New("tick read failed"), errors.New("stop read failed")

type stopResult struct {
	value int64
	err   error
}

// TestSweepMemWatch: stop reports the largest of the first read, the tick reads
// and the read in stop, or a failed read's error and zero, the first failure kept.
func TestSweepMemWatch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		vals []int64
		fail map[int]error
		want int64
		err  error
	}{
		{"peak at first read", []int64{9, 3, 4}, nil, 9, nil},
		{"peak at a tick", []int64{3, 9, 4}, nil, 9, nil},
		{"peak at stop", []int64{3, 4, 9}, nil, 9, nil},
		{"first read fails", []int64{0}, map[int]error{0: errFirstRead}, 0, errFirstRead},
		{"a tick fails", []int64{3, 0, 4}, map[int]error{1: errTickRead}, 0, errTickRead},
		{"the read in stop fails", []int64{3, 4, 0}, map[int]error{2: errStopRead}, 0, errStopRead},
		{"first_error_kept", []int64{3, 0, 0}, map[int]error{1: errTickRead, 2: errStopRead}, 0, errTickRead},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				i := 0
				read := func() (int64, error) {
					v, err := tc.vals[i], tc.fail[i]
					i++
					return v, err
				}
				tick := make(chan time.Time)
				stop := watchPeak(read, tick)
				for j := 0; j < len(tc.vals)-2; j++ {
					synctest.Wait()
					select {
					case tick <- time.Time{}:
					default:
						t.Fatal("watcher is not receiving ticks")
					}
				}
				synctest.Wait()
				returned := make(chan stopResult, 1)
				go func() {
					value, err := stop()
					returned <- stopResult{value, err}
				}()
				synctest.Wait()
				select {
				case got := <-returned:
					if got.value != tc.want || !errors.Is(got.err, tc.err) {
						t.Fatalf("stop() = %d, %v; want %d, %v", got.value, got.err, tc.want, tc.err)
					}
				default:
					t.Fatal("stop did not return")
				}
			})
		})
	}
}
