package land

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	pinAMD64LineRE = regexp.MustCompile(`^sha256-amd64 = "([0-9a-f]{64})"$`)
	pinARM64LineRE = regexp.MustCompile(`^sha256-arm64 = "([0-9a-f]{64})"$`)
)

// ReadPinLines returns the two digest values of manifest's [gt-apply] table.
// It refuses a manifest without exactly one such table holding exactly one
// line of each digest key in the exact form, and RewritePinLines shares every
// one of those refusals (dv-2t4cs).
func ReadPinLines(manifest []byte) (PinDigests, error) {
	_, _, _, d, err := locatePinLines(manifest)
	return d, err
}

// RewritePinLines returns manifest with the two digest lines of its [gt-apply]
// table replaced by d and every other byte unchanged; it returns no bytes when
// the table is not exactly shaped or d is not 64 lowercase hex characters.
func RewritePinLines(manifest []byte, d PinDigests) ([]byte, error) {
	lines, amd, arm, _, err := locatePinLines(manifest)
	if err != nil {
		return nil, err
	}
	if !pinAMD64LineRE.MatchString(`sha256-amd64 = "` + d.AMD64 + `"`) {
		return nil, fmt.Errorf("new sha256-amd64 digest is not 64 lowercase hex characters")
	}
	if !pinARM64LineRE.MatchString(`sha256-arm64 = "` + d.ARM64 + `"`) {
		return nil, fmt.Errorf("new sha256-arm64 digest is not 64 lowercase hex characters")
	}
	lines[amd] = `sha256-amd64 = "` + d.AMD64 + `"` + lines[amd][len(pinLineText(lines[amd])):]
	lines[arm] = `sha256-arm64 = "` + d.ARM64 + `"` + lines[arm][len(pinLineText(lines[arm])):]
	return []byte(strings.Join(lines, "")), nil
}

// locatePinLines splits manifest into lines that keep their endings and returns
// the index of each digest line of the one [gt-apply] table, refusing every
// other shape.
func locatePinLines(manifest []byte) ([]string, int, int, PinDigests, error) {
	lines := strings.SplitAfter(string(manifest), "\n")
	header := -1
	for i, raw := range lines {
		if pinLineText(raw) != "[gt-apply]" {
			continue
		}
		if header >= 0 {
			return nil, 0, 0, PinDigests{}, fmt.Errorf("manifest has more than one [gt-apply] table")
		}
		header = i
	}
	if header < 0 {
		return nil, 0, 0, PinDigests{}, fmt.Errorf("manifest has no [gt-apply] table")
	}
	amdIdx, armIdx := -1, -1
	var amd, arm []string
	for i := header + 1; i < len(lines); i++ {
		text := pinLineText(lines[i])
		if strings.HasPrefix(text, "[") {
			break
		}
		if m := pinAMD64LineRE.FindStringSubmatch(text); m != nil {
			amd, amdIdx = append(amd, m[1]), i
		} else if m := pinARM64LineRE.FindStringSubmatch(text); m != nil {
			arm, armIdx = append(arm, m[1]), i
		}
	}
	if len(amd) != 1 {
		return nil, 0, 0, PinDigests{}, pinLineCountErr("sha256-amd64", len(amd))
	}
	if len(arm) != 1 {
		return nil, 0, 0, PinDigests{}, pinLineCountErr("sha256-arm64", len(arm))
	}
	return lines, amdIdx, armIdx, PinDigests{AMD64: amd[0], ARM64: arm[0]}, nil
}

// pinLineCountErr names the digest line a table is missing or holds twice.
func pinLineCountErr(key string, n int) error {
	if n == 0 {
		return fmt.Errorf("[gt-apply] table has no %s line", key)
	}
	return fmt.Errorf("[gt-apply] table has %d %s lines; want exactly one", n, key)
}

// pinLineText returns raw without its line ending: "\r\n", "\n" or nothing.
func pinLineText(raw string) string {
	if strings.HasSuffix(raw, "\r\n") {
		return raw[:len(raw)-2]
	}
	return strings.TrimSuffix(raw, "\n")
}
