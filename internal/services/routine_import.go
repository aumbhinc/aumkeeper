package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/routines"
	"aumkeeper/internal/sheetimport"
)

// MaxRoutineFileBytes is the largest spreadsheet read as routines.
const MaxRoutineFileBytes = 1 << 20

// RoutineImport is what a spreadsheet would add, read before anything is
// saved (#1427). Excel and CSV are read the same way once their rows are
// out of the file, so both refuse the same things.
type RoutineImport struct {
	Sheet string // the worksheet read; "" for a CSV file
	// Choose lists the worksheets when the owner has to pick one first.
	// Nothing else is set then.
	Choose []ImportSheet
	// Hidden are worksheets hidden in Excel and Others the rest that were
	// not read. Each is named, so nothing is left out in silence.
	Hidden, Others []string
	// HiddenRows are rows hidden or filtered out in Excel. They are read
	// like the others, and named.
	HiddenRows []int
	Rows       []ImportedRoutine
	New        int // rows that add a routine
}

// ImportSheet is a worksheet an owner can choose.
type ImportSheet struct {
	Name   string
	Hidden bool
	Rows   int  // rows with text, the headings included
	Unread bool // it could not be read, or the file has too many sheets
}

// ImportedRoutine is one row of the file, as it would be saved.
type ImportedRoutine struct {
	Line int
	routines.Template
	// Have is a routine with this title that the business keeps already.
	// Importing leaves it as it is.
	Have bool
}

// ReadImport reads a spreadsheet of routines and says what it would add.
// It saves nothing. sheet is the worksheet the owner picked, or "".
func (s *RoutineService) ReadImport(ctx context.Context, acct domain.Account, data []byte, sheet string) (RoutineImport, error) {
	var out RoutineImport
	if err := manager(acct); err != nil {
		return out, err
	}
	if len(data) > MaxRoutineFileBytes {
		return out, RoutineError("Choose a file up to 1 MB.")
	}
	sheets, err := sheetimport.ReadContext(ctx, data)
	switch {
	case errors.Is(err, sheetimport.ErrTooManyRows):
		return out, RoutineError(fmt.Sprintf("Import up to %d rows at a time.", MaxRoutines))
	case errors.Is(err, sheetimport.ErrUnreadable):
		why := strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": ")
		return out, RoutineError("That file could not be read: " + why + ".")
	case err != nil:
		return out, err
	}
	chosen, err := pickSheet(sheets, sheet)
	if err != nil {
		return out, err
	}
	if chosen < 0 {
		for _, sh := range sheets {
			out.Choose = append(out.Choose, ImportSheet{Name: sh.Name, Hidden: sh.Hidden, Rows: len(sh.Rows), Unread: sh.Rows == nil})
		}
		return out, nil
	}
	out.Sheet = sheets[chosen].Name
	for i, sh := range sheets {
		switch {
		case i == chosen:
		case sh.Hidden:
			out.Hidden = append(out.Hidden, sh.Name)
		default:
			out.Others = append(out.Others, sh.Name)
		}
	}
	rows := sheets[chosen].Rows
	if out.Rows, err = routineRows(rows); err != nil {
		return out, err
	}
	for _, r := range rows[1:] {
		if r.Hidden {
			out.HiddenRows = append(out.HiddenRows, r.Line)
		}
	}
	have, err := s.repo.List(ctx, acct.Workspace.ID)
	if err != nil {
		return out, err
	}
	keys := map[string]bool{}
	for _, r := range have {
		if r.Status != domain.RoutineRemoved {
			keys[r.Key] = true
		}
	}
	for i := range out.Rows {
		if out.Rows[i].Have = keys[out.Rows[i].Key]; !out.Rows[i].Have {
			out.New++
		}
	}
	if len(keys)+out.New > MaxRoutines {
		return out, RoutineError(fmt.Sprintf("A business can keep up to %d routines. This file would add %d to your %d. Remove some first.", MaxRoutines, out.New, len(keys)))
	}
	return out, nil
}

// Import reads the file again, as the owner saw it, and adds its rows as
// drafts. Nothing runs until the owner turns them on.
func (s *RoutineService) Import(ctx context.Context, acct domain.Account, data []byte, sheet string) (int, error) {
	in, err := s.ReadImport(ctx, acct, data, sheet)
	if err != nil {
		return 0, err
	}
	if in.Choose != nil {
		return 0, RoutineError("Choose which sheet to read first.")
	}
	list := make([]routines.Template, len(in.Rows))
	for i, r := range in.Rows {
		list[i] = r.Template
	}
	return s.stage(ctx, acct, list)
}

// pickSheet is the worksheet to read: the one named, or the only one shown
// in Excel. -1 means the owner has to choose.
func pickSheet(sheets []sheetimport.Sheet, name string) (int, error) {
	if name != "" {
		for i, sh := range sheets {
			if sh.Name == name && sh.Rows != nil {
				return i, nil
			}
		}
		return 0, RoutineError("That sheet is not in the file, or holds nothing. Choose another one.")
	}
	if len(sheets) == 1 && sheets[0].Rows != nil && !sheets[0].Hidden {
		return 0, nil
	}
	shown := -1
	for i, sh := range sheets {
		if sh.Hidden {
			continue
		}
		if shown >= 0 {
			return -1, nil
		}
		shown = i
	}
	if shown < 0 || sheets[shown].Rows == nil {
		return -1, nil
	}
	return shown, nil
}

// formulaMark is the mark a download puts before a cell that looks like a
// formula, so a spreadsheet shows it as text.
func withoutFormulaMark(c string) string {
	if len(c) > 1 && c[0] == '\'' && strings.ContainsRune("=+-@", rune(c[1])) {
		return c[1:]
	}
	return c
}

var (
	excelErrors = []string{"#N/A", "#VALUE!", "#REF!", "#DIV/0!", "#NUM!", "#NAME?", "#NULL!", "#SPILL!", "#CALC!", "#FIELD!", "#BLOCKED!", "#CONNECT!", "#BUSY!", "#UNKNOWN!", "#GETTING_DATA", sheetimport.NoFormulaValue}
	shownTime   = regexp.MustCompile(`^\d{1,2}:\d{2}(:\d{2})?$`)
	shownDate   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// excelShown says why a cell holds an Excel date, time or percentage where
// words or minutes belong, or "". Such a cell is refused, never turned into
// something the owner didn't write.
func excelShown(r sheetimport.Row, col int, v string) string {
	switch {
	case col < len(r.Percent) && r.Percent[col]:
		return "Excel shows it as a percentage"
	case col >= len(r.Numbers) || !r.Numbers[col]:
		return ""
	case shownTime.MatchString(v):
		return "Excel made it a time (" + v + ")"
	case shownDate.MatchString(v):
		return "Excel made it a date (" + v + ")"
	}
	return ""
}

// routineRows reads the rows under the headings. A bad row stops the whole
// import, and every bad row is named by the number the owner sees.
func routineRows(rows []sheetimport.Row) ([]ImportedRoutine, error) {
	if len(rows) == 0 {
		return nil, RoutineError("The file has no rows.")
	}
	head := rows[0]
	col := map[string]int{}
	for i, h := range head.Cells {
		h = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\ufeff"))), " ", "_")
		if h == "" {
			continue
		}
		if !slices.Contains(CSVColumns, h) {
			return nil, RoutineError(fmt.Sprintf("The heading %q is not one of ours. Use: %s.", h, strings.Join(CSVColumns, ", ")))
		}
		if _, twice := col[h]; twice {
			return nil, RoutineError(fmt.Sprintf("The heading %q is there twice.", h))
		}
		col[h] = i
	}
	for _, need := range []string{"title", "how_often", "steps"} {
		if _, ok := col[need]; !ok {
			return nil, RoutineError("The file needs the columns title, how_often and steps.")
		}
	}
	if len(rows)-1 > MaxRoutines {
		return nil, RoutineError(fmt.Sprintf("Import up to %d rows at a time.", MaxRoutines))
	}
	var out []ImportedRoutine
	var bad []string
	seen := map[string]int{}
	for _, r := range rows[1:] {
		cells := make([]string, len(r.Cells))
		for i, c := range r.Cells {
			cells[i] = withoutFormulaMark(c)
		}
		raw := func(name string) string {
			if i, ok := col[name]; ok && i < len(cells) {
				return cells[i]
			}
			return ""
		}
		get := func(name, def string) string {
			if v := strings.Join(strings.Fields(raw(name)), " "); v != "" {
				return v
			}
			return def
		}
		var errs []error
		for i, c := range cells {
			if slices.Contains(excelErrors, c) {
				errs = append(errs, fmt.Errorf("column %s shows %s, a formula without a value. Fix it in Excel or type the value", columnLetters(i), c))
			}
		}
		// A comma inside a CSV cell without quotation marks moves the rest
		// over, and a lost one moves it back. In Excel a cell can't move,
		// but one without a heading would be lost.
		unnamed := -1
		for i, c := range cells {
			if c != "" && (i >= len(head.Cells) || head.Cells[i] == "") && unnamed < 0 {
				unnamed = i
			}
		}
		switch csvFile := r.Width > 0; {
		case csvFile && (r.Width > head.Width || unnamed >= 0):
			errs = append(errs, errors.New("it has more cells than headings. Put quotation marks around a cell with a comma in it"))
		case csvFile && r.Width < head.Width:
			errs = append(errs, fmt.Errorf("it has %d cells and there are %d headings. Leave a cell empty, but keep its comma", r.Width, head.Width))
		case unnamed >= 0:
			errs = append(errs, fmt.Errorf("column %s has a value but no heading", columnLetters(unnamed)))
		}
		t := routines.Template{
			Title: get("title", ""), Category: categoryKey(get("category", "store")), Department: strings.ToLower(get("department", "store")),
			Role: get("role", routines.AnyoneOnShift), Location: get("location", ""), Priority: strings.ToLower(get("priority", "medium")),
			Cadence: get("how_often", ""), Approval: yes(get("approval", "")),
		}
		t.Key = importKey(t.Title)
		// Steps are split at | and, as Excel lets a cell hold several
		// lines, at each line.
		for _, st := range strings.FieldsFunc(raw("steps"), func(c rune) bool { return c == '|' || c == '\n' || c == '\r' }) {
			if st = strings.Join(strings.Fields(st), " "); st != "" {
				t.Steps = append(t.Steps, st)
			}
		}
		if a := get("approval", ""); a != "" && !yes(a) && !slices.Contains([]string{"no", "n", "false", "0"}, strings.ToLower(a)) {
			errs = append(errs, fmt.Errorf("approval should be yes or no, not %q", a))
		}
		why := excelShown(r, col["how_often"], t.Cadence)
		if why != "" {
			errs = append(errs, fmt.Errorf("how_often should be words, like daily at 05:30, but %s. Format the column as Text in Excel and type it again", why))
		}
		if d := get("due_minutes", ""); d != "" {
			i := col["due_minutes"]
			var err error
			if why := excelShown(r, i, d); why != "" {
				errs = append(errs, fmt.Errorf("due_minutes should be a whole number of minutes, like 30, but %s", why))
			} else if t.DueMinutes, err = strconv.Atoi(d); err != nil || t.DueMinutes < 1 {
				errs = append(errs, errors.New("due_minutes must be a whole number"))
			}
		}
		var err error
		if t.Proof, err = parseProof(get("proof", "")); err != nil {
			errs = append(errs, err)
		}
		if first, dup := seen[t.Key]; dup && t.Title != "" {
			errs = append(errs, fmt.Errorf("same title as row %d", first))
		}
		seen[t.Key] = r.Line
		check := t
		if why != "" {
			check.Cadence = "daily" // so the rest is still checked, and the timing named once
		}
		errs = append(errs, check.Validate())
		if err := errors.Join(errs...); err != nil {
			bad = append(bad, fmt.Sprintf("Row %d: %s.", r.Line, strings.ReplaceAll(err.Error(), "\n", "; ")))
		}
		out = append(out, ImportedRoutine{Line: r.Line, Template: t})
	}
	if len(bad) > 0 {
		more := ""
		if len(bad) > 10 {
			more = fmt.Sprintf(" And %d more rows.", len(bad)-10)
			bad = bad[:10]
		}
		return nil, RoutineError("Nothing was imported. " + strings.Join(bad, " ") + more)
	}
	if len(out) == 0 {
		return nil, RoutineError("The file has no rows under its header.")
	}
	return out, nil
}
