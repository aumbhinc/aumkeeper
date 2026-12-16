package sheetimport

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
)

// Limits that keep a hostile or broken workbook from using up memory.
const (
	maxXLSXPart  = 16 << 20 // bytes of any one XML part, uncompressed
	maxXLSXRows  = 5000
	maxXLSXCells = 200 // columns per row
)

// readXLSX reads the first worksheet of an Excel workbook. Formulas give
// their cached value; numbers are written without Excel's floating-point
// noise, so 12.5 stays 12.5 and a 13-digit barcode keeps every digit.
func readXLSX(src []byte) ([]Row, error) {
	zr, err := zip.NewReader(bytes.NewReader(src), int64(len(src)))
	if err != nil {
		return nil, unreadable("the Excel file could not be opened")
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[strings.TrimPrefix(f.Name, "/")] = f
	}
	sheet := firstSheetPath(files)
	if sheet == "" || files[sheet] == nil {
		return nil, unreadable("the Excel file has no worksheet")
	}
	shared, err := sharedStrings(files["xl/sharedStrings.xml"])
	if err != nil {
		return nil, err
	}
	data, err := readPart(files[sheet])
	if err != nil {
		return nil, err
	}
	var ws struct {
		Rows []struct {
			R     int `xml:"r,attr"`
			Cells []struct {
				Ref    string `xml:"r,attr"`
				Type   string `xml:"t,attr"`
				Value  string `xml:"v"`
				Inline struct {
					Text string `xml:",innerxml"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.Unmarshal(data, &ws); err != nil {
		return nil, unreadable("the Excel worksheet could not be read")
	}
	if len(ws.Rows) > maxXLSXRows {
		return nil, unreadable("the worksheet has more than %d rows", maxXLSXRows)
	}
	var out []Row
	for i, wr := range ws.Rows {
		line := wr.R
		if line == 0 {
			line = i + 1
		}
		var cells []string
		for j, c := range wr.Cells {
			col := j
			if c.Ref != "" {
				if n, ok := columnIndex(c.Ref); ok {
					col = n
				}
			}
			if col >= maxXLSXCells {
				continue
			}
			for len(cells) <= col {
				cells = append(cells, "")
			}
			switch c.Type {
			case "s":
				if n, err := strconv.Atoi(c.Value); err == nil && n >= 0 && n < len(shared) {
					cells[col] = shared[n]
				}
			case "inlineStr":
				cells[col] = innerText(c.Inline.Text)
			case "b":
				cells[col] = map[string]string{"1": "TRUE", "0": "FALSE"}[c.Value]
			case "str", "e":
				cells[col] = c.Value
			default:
				cells[col] = plainNumber(c.Value)
			}
		}
		if row, ok := tidy(cells); ok {
			out = append(out, Row{Line: line, Cells: row})
		}
	}
	if len(out) == 0 {
		return nil, unreadable("the first worksheet is empty")
	}
	return out, nil
}

// firstSheetPath follows workbook.xml and its relationships to the first
// sheet, falling back to the usual name.
func firstSheetPath(files map[string]*zip.File) string {
	const fallback = "xl/worksheets/sheet1.xml"
	wb, err := readPart(files["xl/workbook.xml"])
	if err != nil {
		return fallback
	}
	var book struct {
		Sheets []struct {
			ID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if xml.Unmarshal(wb, &book) != nil || len(book.Sheets) == 0 {
		return fallback
	}
	rels, err := readPart(files["xl/_rels/workbook.xml.rels"])
	if err != nil {
		return fallback
	}
	var rel struct {
		Items []struct {
			ID     string `xml:"Id,attr"`
			Target string `xml:"Target,attr"`
		} `xml:"Relationship"`
	}
	if xml.Unmarshal(rels, &rel) != nil {
		return fallback
	}
	for _, r := range rel.Items {
		if r.ID == book.Sheets[0].ID {
			if strings.HasPrefix(r.Target, "/") {
				return strings.TrimPrefix(r.Target, "/")
			}
			return path.Clean(path.Join("xl", r.Target))
		}
	}
	return fallback
}

func sharedStrings(f *zip.File) ([]string, error) {
	if f == nil {
		return nil, nil
	}
	data, err := readPart(f)
	if err != nil {
		return nil, err
	}
	var sst struct {
		Items []struct {
			Text string `xml:",innerxml"`
		} `xml:"si"`
	}
	if err := xml.Unmarshal(data, &sst); err != nil {
		return nil, unreadable("the Excel text could not be read")
	}
	out := make([]string, len(sst.Items))
	for i, it := range sst.Items {
		out[i] = innerText(it.Text)
	}
	return out, nil
}

// innerText joins the <t> runs of a rich-text cell, skipping phonetic
// guides (<rPh>).
func innerText(inner string) string {
	d := xml.NewDecoder(strings.NewReader("<x>" + inner + "</x>"))
	var b strings.Builder
	depthT, skip := 0, 0
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				depthT++
			case "rPh":
				skip++
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				depthT--
			case "rPh":
				skip--
			}
		case xml.CharData:
			if depthT > 0 && skip == 0 {
				b.Write(t)
			}
		}
	}
	return b.String()
}

func readPart(f *zip.File) ([]byte, error) {
	if f == nil {
		return nil, unreadable("the Excel file is incomplete")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, unreadable("the Excel file could not be opened")
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxXLSXPart+1))
	if err != nil {
		return nil, unreadable("the Excel file could not be opened")
	}
	if len(data) > maxXLSXPart {
		return nil, unreadable("the Excel file is too large")
	}
	return data, nil
}

// columnIndex turns a cell reference such as "C12" into 2.
func columnIndex(ref string) (int, bool) {
	n := 0
	i := 0
	for ; i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z'; i++ {
		n = n*26 + int(ref[i]-'A'+1)
		if n > 16384 {
			return 0, false
		}
	}
	if i == 0 {
		return 0, false
	}
	return n - 1, true
}

// plainNumber writes a stored number the way a person would type it:
// 12.5 not 12.499999999999998, 123456789012 not 1.23456789012E+11.
func plainNumber(v string) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return v
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e15 {
		return strconv.FormatFloat(f, 'f', 0, 64)
	}
	// Fifteen significant digits is what Excel itself shows.
	r, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 15, 64), 64)
	return strconv.FormatFloat(r, 'f', -1, 64)
}
