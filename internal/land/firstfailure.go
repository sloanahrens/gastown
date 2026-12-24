package land

import "strings"

// firstFailureBlockLines bounds the first failure block a gate tail carries.
const firstFailureBlockLines = 20

// firstFailureTail puts the raw log's first failure block, capped at
// firstFailureBlockLines, ahead of the excerpt failureExcerpt produces: the
// block, "...", then the excerpt without the lines the block already holds,
// keeping the excerpt's last lines when the whole exceeds budget. A log holding
// no build error block and no --- FAIL line, or one whose excerpt already
// holds the block, gives the excerpt unchanged, with no "..." line.
func firstFailureTail(log string, budget int) string {
	if budget <= 0 {
		return ""
	}
	excerpt := gateNoiseExcerpt(failureExcerpt(excerptSource(gateNoiseLog(log)), budget))
	block := capFirstFailure(firstFailureBlock(logLines(log)))
	if len(block) == 0 {
		return excerpt
	}
	if strings.Contains("\n"+excerpt, "\n"+strings.Join(block, "\n")+"\n") {
		return excerpt
	}
	if len(block) >= budget {
		return strings.Join(block[:budget], "\n") + "\n"
	}
	held := map[string]int{}
	for _, line := range block {
		held[line]++
	}
	var rest []string
	if body := strings.TrimSuffix(excerpt, "\n"); body != "" {
		rest = strings.Split(body, "\n")
	}
	out := append([]string{}, block...)
	room := budget - len(block) - 1
	var tail []string
	for _, line := range rest {
		if held[line] > 0 {
			held[line]--
			continue
		}
		tail = append(tail, line)
	}
	if len(tail) > room {
		tail = tail[len(tail)-room:]
	}
	if len(tail) > 0 {
		out = append(append(out, "..."), tail...)
	}
	return strings.Join(out, "\n") + "\n"
}

// firstFailureBlock is the first failure in the raw log's lines: a build error
// block ("# " header lines, after any further "# " lines, followed by at least
// one file:line finding with or without a "vet: " prefix) or a test failure
// (--- FAIL, the indented lines directly above it, and the indented lines after
// it), whichever comes first.
func firstFailureBlock(lines []string) []string {
	for i, line := range lines {
		if strings.HasPrefix(line, "# ") {
			j := i
			for j < len(lines) && strings.HasPrefix(lines[j], "# ") {
				j++
			}
			k := j
			for k < len(lines) && fileLineRE.MatchString(strings.TrimPrefix(lines[k], "vet: ")) {
				k++
			}
			if k > j {
				return lines[i:k]
			}
			continue
		}
		if failedTestRE.MatchString(line) {
			lo := i
			for lo > 0 && (strings.HasPrefix(lines[lo-1], " ") || strings.HasPrefix(lines[lo-1], "\t")) {
				lo--
			}
			hi := i + 1
			for hi < len(lines) && (strings.HasPrefix(lines[hi], " ") || strings.HasPrefix(lines[hi], "\t")) {
				hi++
			}
			return lines[lo:hi]
		}
	}
	return nil
}

// capFirstFailure keeps a build error's header or a test failure's --- FAIL
// line and the message lines nearest to it when a block exceeds its cap.
func capFirstFailure(block []string) []string {
	if len(block) <= firstFailureBlockLines {
		return block
	}
	at := -1
	for i, line := range block {
		if failedTestRE.MatchString(line) {
			at = i
			break
		}
	}
	if at < 0 {
		return block[:firstFailureBlockLines]
	}
	lo, hi := 0, len(block)
	for hi-lo > firstFailureBlockLines {
		if at-lo >= hi-1-at {
			lo++
		} else {
			hi--
		}
	}
	return block[lo:hi]
}
