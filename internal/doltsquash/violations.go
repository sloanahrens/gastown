package doltsquash

import (
	"context"
	"fmt"
	"strconv"
)

const sqlConstraintViolations = "SELECT `table`, num_violations FROM dolt_constraint_violations"

// clearForeignKeyViolations deletes every constraint violation record when all are foreign key violations, stages them, and returns the sum of num_violations.
func (s *designStep) clearForeignKeyViolations(ctx context.Context) (int64, error) {
	conflicts, err := s.number(ctx, "SELECT COUNT(*) FROM dolt_conflicts")
	if err != nil {
		return 0, err
	}
	if conflicts > 0 {
		return 0, fmt.Errorf("doltsquash: dolt_conflicts holds %d records: a data conflict cannot be cleared, only foreign key violations", conflicts)
	}
	rows, err := s.exec(ctx, sqlConstraintViolations)
	if err != nil {
		return 0, err
	}
	where := fmt.Sprintf("doltsquash: statement %d (%s)", s.n, shortStatement(sqlConstraintViolations))
	if len(rows.Data) == 0 {
		return 0, fmt.Errorf("%s listed no constraint violation: there is nothing to clear", where)
	}
	var total int64
	for i, record := range rows.Data {
		if len(record) != 2 {
			return 0, fmt.Errorf("%s returned record %d of %d values, want table and num_violations", where, i, len(record))
		}
		table := record[0]
		if table == "" {
			return 0, fmt.Errorf("%s returned record %d with an empty table name", where, i)
		}
		n, err := strconv.ParseInt(record[1], 10, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s returned num_violations %q for table %q, want a non-negative count", where, record[1], table)
		}
		violations := quoteIdent("dolt_constraint_violations_" + table)
		other, err := s.number(ctx, "SELECT COUNT(*) FROM "+violations+" WHERE violation_type <> 'foreign key'")
		if err != nil {
			return 0, err
		}
		if other > 0 {
			return 0, fmt.Errorf("doltsquash: table %q holds %d constraint violations that are not foreign key violations: only foreign key violations can be cleared", table, other)
		}
		if _, err := s.exec(ctx, "DELETE FROM "+violations); err != nil {
			return 0, err
		}
		total += n
	}
	if _, err := s.exec(ctx, "CALL DOLT_ADD('-A')"); err != nil {
		return 0, err
	}
	return total, nil
}
