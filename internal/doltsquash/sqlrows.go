package doltsquash

import "database/sql"

// ScanRows reads an open result set into Rows, with a NULL value read as "".
func ScanRows(rows *sql.Rows) (Rows, error) {
	columns, err := rows.Columns()
	if err != nil {
		return Rows{}, err
	}
	values := make([]sql.NullString, len(columns))
	scan := make([]any, len(columns))
	for i := range values {
		scan[i] = &values[i]
	}
	data := make([][]string, 0)
	for rows.Next() {
		if err := rows.Scan(scan...); err != nil {
			return Rows{}, err
		}
		record := make([]string, len(columns))
		for i, v := range values {
			record[i] = v.String
		}
		data = append(data, record)
	}
	if err := rows.Err(); err != nil {
		return Rows{}, err
	}
	return Rows{Columns: columns, Data: data}, nil
}
