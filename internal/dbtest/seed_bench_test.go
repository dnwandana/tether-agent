package dbtest

import "testing"

// BenchmarkSeedDBSize reports the size of the seeded file after VACUUM. It shows the size
// cost of the read indexes.
func BenchmarkSeedDBSize(b *testing.B) {
	d := Open(b, Seeded())
	for b.Loop() {
		if _, err := d.Exec(`VACUUM`); err != nil {
			b.Fatal(err)
		}
	}
	var size int64
	if err := d.QueryRow(`SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&size); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(size), "B")
}
