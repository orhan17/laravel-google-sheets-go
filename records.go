package sheets

// Record is a row keyed by the header row's values.
type Record map[string]any

// String returns the value under key as text, "" when it is missing.
func (r Record) String(key string) string {
	return text(r[key])
}

// Records are rows keyed by the header row's values, in the sheet's order.
type Records []Record

// Combine keys each row by header's values, as the Laravel package's
// collection method does. A row shorter than the header gets "" for the
// missing cells, and cells past the header are left out.
func Combine(header []any, rows [][]any) Records {
	names := make([]string, len(header))
	for i, name := range header {
		names[i] = text(name)
	}

	records := make(Records, 0, len(rows))
	for _, row := range rows {
		record := make(Record, len(names))
		for i, name := range names {
			var value any = ""
			if i < len(row) {
				value = row[i]
			}
			record[name] = value
		}
		records = append(records, record)
	}

	return records
}

// Pluck returns the values under key.
func (rs Records) Pluck(key string) []any {
	values := make([]any, len(rs))
	for i, record := range rs {
		values[i] = record[key]
	}

	return values
}

// Where returns the records whose value under key is value, compared as
// text, so 1 matches "1".
func (rs Records) Where(key string, value any) Records {
	want := text(value)

	return rs.Filter(func(record Record) bool { return record.String(key) == want })
}

// Filter returns the records keep returns true for.
func (rs Records) Filter(keep func(record Record) bool) Records {
	kept := Records{}
	for _, record := range rs {
		if keep != nil && keep(record) {
			kept = append(kept, record)
		}
	}

	return kept
}

// KeyBy returns the records by their value under key, as text. A later
// record replaces an earlier one with the same value.
func (rs Records) KeyBy(key string) map[string]Record {
	keyed := make(map[string]Record, len(rs))
	for _, record := range rs {
		keyed[record.String(key)] = record
	}

	return keyed
}
