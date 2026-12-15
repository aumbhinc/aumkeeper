package handlers

import (
	"encoding/csv"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestCSVCents(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{0, "0.00"},
		{5, "0.05"},
		{-5, "-0.05"},
		{-99, "-0.99"},
		{-100, "-1.00"},
		{-150, "-1.50"},
		{123456, "1234.56"},
		{-1, "-0.01"},
		{math.MaxInt64, "92233720368547758.07"},
		{math.MinInt64 + 1, "-92233720368547758.07"},
		{math.MinInt64, "-92233720368547758.08"},
	} {
		if got := csvCents(tc.in); got != tc.want {
			t.Errorf("csvCents(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStatementCSVNegativeUnderOneDollar(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := domain.CustomerStatement{
		From:    day,
		To:      day.AddDate(0, 0, 10),
		Opening: -5,
		Lines: []domain.StatementLine{
			{Date: day.AddDate(0, 0, 2), Kind: domain.StatementInvoice, Invoice: 7, Cents: 3},
		},
	}
	st.Finish()

	rec := httptest.NewRecorder()
	writeStatementCSV(rec, domain.Customer{ID: 4}, st)

	rows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4: %v", len(rows), rows)
	}
	if got := rows[1][4]; got != "-0.05" {
		t.Errorf("opening cell = %q, want -0.05", got)
	}
	if rows[2][2] != "0.03" || rows[2][3] != "" || rows[2][4] != "-0.02" {
		t.Errorf("line row = %v, want charge 0.03, no reduction, balance -0.02", rows[2])
	}
	if got := rows[3][4]; got != "-0.02" {
		t.Errorf("closing cell = %q, want -0.02", got)
	}
}

// The reduction column and the signed columns must not overflow at the
// int64 bounds (review of 15:04Z on #789).
func TestCSVMagnitudeBounds(t *testing.T) {
	for _, tc := range []struct {
		in   int64
		want string
	}{
		{0, "0.00"},
		{-1, "0.01"},
		{-99, "0.99"},
		{-100, "1.00"},
		{math.MaxInt64, "92233720368547758.07"},
		{math.MinInt64 + 1, "92233720368547758.07"},
		{math.MinInt64, "92233720368547758.08"},
	} {
		if got := csvMagnitude(tc.in); got != tc.want {
			t.Errorf("csvMagnitude(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStatementCSVMinInt64Reduction(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := domain.CustomerStatement{
		From: day, To: day, Opening: 0, Closing: math.MinInt64,
		Lines: []domain.StatementLine{
			{Date: day, Kind: domain.StatementPayment, Note: "cash", Invoice: 7, Cents: math.MinInt64, Balance: math.MinInt64},
		},
	}
	rec := httptest.NewRecorder()
	writeStatementCSV(rec, domain.Customer{ID: 4}, st)
	rows, err := csv.NewReader(rec.Body).ReadAll()
	if err != nil || len(rows) != 4 {
		t.Fatalf("parse csv: %v %v", rows, err)
	}
	if rows[2][2] != "" || rows[2][3] != "92233720368547758.08" || rows[2][4] != "-92233720368547758.08" {
		t.Errorf("line row = %v, want no charge, reduction 92233720368547758.08, balance -92233720368547758.08", rows[2])
	}
	if got := rows[3][4]; got != "-92233720368547758.08" {
		t.Errorf("closing cell = %q", got)
	}
}
