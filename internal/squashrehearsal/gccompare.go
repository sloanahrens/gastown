package squashrehearsal

import (
	"fmt"
	"slices"

	"github.com/steveyegge/gastown/internal/doltsquash"
)

// CompareAfterGC reports whether the gc left every table as BEFORE held it,
// naming the first table that differs and reporting a moved tip as not compared.
func CompareAfterGC(pre, post doltsquash.Before) (compared bool, err error) {
	if post.Tip != pre.Tip {
		return false, nil
	}
	if slices.Equal(post.Tables, pre.Tables) {
		return true, nil
	}
	return true, fmt.Errorf("squashrehearsal: table %q differs after the gc at tip %s",
		firstTableChange(pre.Tables, post.Tables), pre.Tip)
}

// firstTableChange names the first table two name-ordered slices disagree
// on, or returns "" when they hold the same tables.
func firstTableChange(pre, post []doltsquash.TableState) string {
	i, j := 0, 0
	for i < len(pre) && j < len(post) && pre[i] == post[j] {
		i++
		j++
	}
	if i == len(pre) && j == len(post) {
		return ""
	}
	if i == len(pre) || j < len(post) && post[j].Table < pre[i].Table {
		return post[j].Table
	}
	return pre[i].Table
}
