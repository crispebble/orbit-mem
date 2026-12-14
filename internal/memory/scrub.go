package memory

import "database/sql"

// scrubCorrectionQuotesTx removes the user's quoted words from correction events.
// Correction events keep neither the quote nor a hash of it (2026-12-14); older
// versions wrote `data.quote`, and an older server may write it again, so every
// write open runs this. It is idempotent: when no correction event holds a quote
// it writes nothing; the lookup reads only correction events (index events_kind).
// Other keys, other event kinds and the number of events are left as they are. A row
// whose data is not JSON is skipped (json_valid), as the readers skip it, so it cannot
// block every write open.
func scrubCorrectionQuotesTx(tx *sql.Tx) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM events WHERE kind='correction' AND CASE WHEN json_valid(data) THEN json_extract(data,'$.quote') END IS NOT NULL LIMIT 1`).Scan(&one)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE events SET data=json_remove(data,'$.quote') WHERE kind='correction' AND CASE WHEN json_valid(data) THEN json_extract(data,'$.quote') END IS NOT NULL`)
	return err
}
