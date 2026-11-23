package db

import "testing"

func TestMaxParams(t *testing.T) {
	tests := []struct {
		name    string
		dialect Dialect
		want    int
	}{
		{name: "sqlite", dialect: QuestionDialect("sqlite", true, true), want: 999},
		{name: "postgres", dialect: DollarDialect("postgres"), want: 65535},
		{name: "mysql", dialect: QuestionDialect("mysql", false, true), want: 65535},
		{name: "unknown defaults to 65535", dialect: QuestionDialect("custom", false, false), want: 65535},
		{name: "nil", dialect: nil, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maxParams(tt.dialect); got != tt.want {
				t.Fatalf("maxParams(%v) = %d, want %d", tt.dialect, got, tt.want)
			}
		})
	}
}

func TestBatchRowsPerChunk(t *testing.T) {
	tests := []struct {
		name    string
		columns int
		limit   int
		want    int
	}{
		{name: "sqlite one column", columns: 1, limit: 999, want: 999},
		{name: "sqlite five columns", columns: 5, limit: 999, want: 199},
		{name: "postgres wide", columns: 100, limit: 65535, want: 655},
		{name: "no columns", columns: 0, limit: 999, want: 0},
		{name: "no limit", columns: 3, limit: 0, want: 0},
		{name: "columns exceed limit", columns: 1000, limit: 999, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := batchRowsPerChunk(tt.columns, tt.limit); got != tt.want {
				t.Fatalf("batchRowsPerChunk(%d, %d) = %d, want %d", tt.columns, tt.limit, got, tt.want)
			}
		})
	}
}
