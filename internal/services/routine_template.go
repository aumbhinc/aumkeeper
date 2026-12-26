package services

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// RoutineTemplate is the blank sheet an owner can download to write their
// own routines (#1427): the headings the import reads and one example for
// each kind of timing. Each example is a routine the import accepts.
func RoutineTemplate() [][]string {
	return [][]string{
		CSVColumns,
		{"Check the restrooms", "Cleaning and sanitation", "store", "anyone on shift", "Restrooms", "medium", "every 30 minutes 06:00-22:00", "15", "Refill soap and paper | Wipe the sinks | Empty the bins", "photo:Restroom", "no"},
		{"Check hot-holding temperatures", "Food safety", "kitchen", "Cook", "Hot case", "high", "every 2 hours kitchen", "15", "Probe each item | Throw out anything below 135 degrees", "temperature:Hot case:135:-", "no"},
		{"Check doors and cameras", "Security and incidents", "store", "anyone on shift", "Front counter", "medium", "every 2 hours night", "15", "Look at each camera | Check the back door is locked", "", "no"},
		{"Count the drawer", "Cash reconciliation", "store", "Cashier", "Front counter", "high", "shift start", "15", "Count the drawer | Write the total", "number:Drawer total", "no"},
		{"Hand over the shift", "Staff management", "management", "Shift lead", "Front counter", "medium", "shift end", "20", "Note what is still open | Tell the next shift", "note:What is still open", "no"},
		{"Open the store", "Convenience store", "store", "anyone on shift", "Front door", "medium", "daily at 05:30", "30", "Unlock the doors | Turn on lights and screens", "", "no"},
		{"Get ready for the night", "Security and incidents", "store", "Shift lead", "Front counter", "high", "daily at 30 minutes before night", "30", "Lock the back door | Put the cash in the safe", "", "yes"},
		{"Check dates in the coolers", "Inventory and receiving", "store", "anyone on shift", "Coolers", "medium", "weekly on mon,thu at 10:00", "60", "Pull anything past its date | Write down what you pulled", "note:What was pulled", "no"},
		{"Clean the ice machine", "Maintenance", "maintenance", "anyone on shift", "Ice machine", "medium", "monthly on day 1 at 09:00", "120", "Empty the bin | Wash and sanitize it", "photo:Clean ice bin", "yes"},
		{"Check the fire extinguishers", "Regulatory compliance", "store", "Shift lead", "Whole store", "high", "quarterly on day 1", "60", "Check each gauge is in the green | Check each tag is signed", "photo:Extinguisher tags", "yes"},
		{"Put away the delivery", "Inventory and receiving", "store", "anyone on shift", "Stockroom", "medium", "on delivery", "60", "Check it against the invoice | Put cold items away first", "", "no"},
	}
}

// RoutineTemplateXLSX is RoutineTemplate as an Excel workbook. Every column
// but due_minutes is formatted as text, so what the owner types there,
// such as 05:30, stays words and Excel doesn't make it a time.
func RoutineTemplateXLSX() ([]byte, error) {
	rows := RoutineTemplate()
	minutes := -1
	for i, c := range CSVColumns {
		if c == "due_minutes" {
			minutes = i
		}
	}
	var sheet strings.Builder
	sheet.WriteString(xml.Header + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sheet.WriteString(`<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews><cols>`)
	for i := range CSVColumns {
		style, width := 1, 24
		if i == minutes {
			style, width = 0, 12
		}
		fmt.Fprintf(&sheet, `<col min="%d" max="%d" width="%d" style="%d" customWidth="1"/>`, i+1, i+1, width, style)
	}
	sheet.WriteString(`</cols><sheetData>`)
	for r, row := range rows {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, v := range row {
			ref := columnLetters(c) + strconv.Itoa(r+1)
			switch {
			case r == 0:
				fmt.Fprintf(&sheet, `<c r="%s" s="2" t="inlineStr"><is><t>%s</t></is></c>`, ref, escapeXML(v))
			case c == minutes:
				fmt.Fprintf(&sheet, `<c r="%s"><v>%s</v></c>`, ref, escapeXML(v))
			default:
				fmt.Fprintf(&sheet, `<c r="%s" s="1" t="inlineStr"><is><t>%s</t></is></c>`, ref, escapeXML(v))
			}
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)

	parts := []struct{ name, body string }{
		{"[Content_Types].xml", xml.Header + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
			`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
			`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/></Types>`},
		{"_rels/.rels", xml.Header + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", xml.Header + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets><sheet name="Routines" sheetId="1" r:id="rId1"/></sheets></workbook>`},
		{"xl/_rels/workbook.xml.rels", xml.Header + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/></Relationships>`},
		{"xl/styles.xml", xml.Header + `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
			`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
			`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
			`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
			`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
			`<cellXfs count="3"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>` +
			`<xf numFmtId="49" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>` +
			`<xf numFmtId="49" fontId="1" fillId="0" borderId="0" xfId="0" applyNumberFormat="1" applyFont="1"/></cellXfs>` +
			`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>`},
		{"xl/worksheets/sheet1.xml", sheet.String()},
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, p := range parts {
		w, err := z.Create(p.name)
		if err == nil {
			_, err = w.Write([]byte(p.body))
		}
		if err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func escapeXML(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
