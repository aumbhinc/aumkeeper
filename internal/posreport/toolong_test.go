package posreport

import (
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/sheetimport"
)

// A long report is told about rows, not products, and what to export instead.
func TestTooLongReportSaysRows(t *testing.T) {
	_, err := Read([]byte("Item,Qty,Net Sales\n"+strings.Repeat("Tea,1,2.00\n", 10_100)), Options{Exponent: 2})
	if !errors.Is(err, sheetimport.ErrUnreadable) || !strings.Contains(err.Error(), "10,000 rows") || strings.Contains(err.Error(), "products.") {
		t.Fatalf("got %v", err)
	}
}
