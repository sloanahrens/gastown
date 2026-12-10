package land

// PackagesFromLog reads a gate job log's per-package ok and FAIL lines, in log order, timestamps stripped (gt-7sgyjz).
func PackagesFromLog(log string) []PackageResult {
	return parseGoTestOutput(log)
}

// FailureExcerptFromLog reads a gate job log's failure excerpt, at most budget lines, timestamps stripped (gt-7sgyjz).
func FailureExcerptFromLog(log string, budget int) string {
	return failureExcerpt(log, budget)
}
