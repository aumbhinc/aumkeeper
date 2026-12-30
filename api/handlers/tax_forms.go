package handlers

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"github.com/go-pdf/fpdf"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed tax_forms.html
var taxHTML string
var taxPage = template.Must(template.New("tax").Parse(taxHTML))

type taxForms struct {
	pool *pgxpool.Pool
	box  cipher.AEAD
}

func taxFormsEnabled() bool {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("TAX_FORMS_KEY"))
	return err == nil && len(key) == 32
}

func NewTaxForms(pool *pgxpool.Pool, key string) http.Handler {
	h := &taxForms{pool: pool}
	if k, e := base64.StdEncoding.DecodeString(key); e == nil && len(k) == 32 {
		b, _ := aes.NewCipher(k)
		h.box, _ = cipher.NewGCMWithRandomNonce(b)
	}
	return h
}

type taxProfile struct{ Name, DBA, Address, City, Class, Kind, TIN, Status, Signer string }

var taxClasses = []string{"Individual/sole proprietor", "C corporation", "S corporation", "Partnership", "Trust/estate", "LLC - C", "LLC - S", "LLC - P"}
var taxText = regexp.MustCompile("^[ -~]{1,80}$")
var taxDigits = regexp.MustCompile("^[0-9]{9}$")

func (p taxProfile) valid() bool {
	return taxText.MatchString(p.Name) && (p.DBA == "" || taxText.MatchString(p.DBA)) && taxText.MatchString(p.Address) && taxText.MatchString(p.City) && taxText.MatchString(p.Signer) && slices.Contains(taxClasses, p.Class) && (p.Kind == "EIN" || p.Kind == "SSN" && p.Class == "Individual/sole proprietor") && taxDigits.MatchString(p.TIN) && (p.Status == "subject" || p.Status == "clear")
}

const oath = "Under penalties of perjury, I certify that:"

var statements = []string{
	"1. The number shown on this form is my correct taxpayer identification number (or I am waiting for a number to be issued to me); and",
	"2. I am not subject to backup withholding because (a) I am exempt from backup withholding, or (b) I have not been notified by the Internal Revenue Service (IRS) that I am subject to backup withholding as a result of a failure to report all interest or dividends, or (c) the IRS has notified me that I am no longer subject to backup withholding; and",
	"3. I am a U.S. citizen or other U.S. person (as defined in the IRS Form W-9 instructions); and",
	"4. The FATCA code(s) entered on this form (if any) indicating that I am exempt from FATCA reporting is correct.",
}

func (p taxProfile) pdf(signed string) ([]byte, error) {
	d := fpdf.New("P", "mm", "Letter", "")
	d.AddPage()
	d.SetFont("Helvetica", "B", 16)
	d.CellFormat(0, 12, "Substitute Form W-9", "", 1, "L", false, 0, "")
	d.SetFont("Helvetica", "", 11)
	for _, line := range []string{"Request for Taxpayer Identification Number and Certification", "Give to the requester. Do not send to the IRS.", "1   Name: " + p.Name, "2   Business or disregarded entity: " + p.DBA, "3a Federal tax classification: " + p.Class, "5   Address: " + p.Address, "6   City, state and ZIP: " + p.City, "Part I     " + p.Kind + ": " + p.TIN} {
		d.MultiCell(0, 6, line, "", "L", false)
	}
	if signed == "" {
		d.SetFont("Helvetica", "B", 13)
		d.MultiCell(0, 9, "UNSIGNED REVIEW COPY", "", "L", false)
	}
	d.SetFont("Helvetica", "B", 11)
	d.MultiCell(0, 8, "Part II    Certification\n"+oath, "", "L", false)
	d.SetFont("Helvetica", "", 11)
	for i, s := range statements {
		if i == 1 && p.Status == "subject" {
			s = "2. OMITTED - currently subject to backup withholding."
		}
		d.MultiCell(0, 6, s, "", "L", false)
	}
	if signed != "" {
		d.MultiCell(0, 8, "Electronically signed by "+p.Signer+" on "+signed, "", "L", false)
	}
	var out bytes.Buffer
	err := d.Output(&out)
	return out.Bytes(), err
}

type taxRow struct {
	ID                       int64
	Name, State, Date, Email string
	Document                 int64
}

var vendorAddress = regexp.MustCompile("^[a-zA-Z0-9._+-]+@[a-zA-Z0-9.-]+$")

func (row taxRow) RequestURL() string {
	if !vendorAddress.MatchString(row.Email) {
		return ""
	}
	u := url.URL{Scheme: "mailto", Opaque: row.Email}
	u.RawQuery = strings.ReplaceAll(url.Values{"subject": {"Request for current Form W-9"}, "body": {"Please provide your current signed Form W-9 through our agreed secure channel. Please do not email a taxpayer ID in plain text."}}.Encode(), "+", "%20")
	return u.String()
}

type taxView struct {
	Guide               bool
	PriorYear           int
	P                   taxProfile
	Revision            int64
	Classes, Statements []string
	Oath                string
	Vendors, History    []taxRow
	Signed              bool
}

func (h *taxForms) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner || acct.User.ID <= 0 {
		http.Error(w, "Owner access required", 403)
		return
	}
	if h.box == nil {
		http.Error(w, "Tax forms require secure storage configuration.", 503)
		return
	}
	ctx := r.Context()
	ws := acct.Workspace.ID
	fail := func() { http.Error(w, "Unable to open tax records. Please try again.", 500) }
	bad := func() { http.Error(w, "Check the fields and reload the latest profile before continuing.", 400) }
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		fail()
		return
	}
	defer tx.Rollback(ctx)
	if r.Method == http.MethodPost {
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", -int64(ws)); err != nil {
			fail()
			return
		}
	}
	aad := func(id int64, kind string, vendor int64) []byte {
		return fmt.Appendf(nil, "tax/v1/%d/%d/%s/%d", ws, id, kind, vendor)
	}
	download := func(data []byte) {
		w.Header().Set("Content-Disposition", "attachment; filename=w9.pdf")
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = w.Write(data)
	}
	if raw := r.URL.Query().Get("document"); raw != "" && r.Method == http.MethodGet {
		id, e := strconv.ParseInt(raw, 10, 64)
		var data []byte
		var kind string
		var vendor int64
		if e != nil || tx.QueryRow(ctx, "SELECT payload, kind, coalesce(supplier_id,0) FROM tax_records WHERE workspace_id=$1 AND id=$2 AND kind IN ('signed','received')", ws, id).Scan(&data, &kind, &vendor) != nil {
			http.NotFound(w, r)
			return
		}
		plain, e := h.box.Open(nil, nil, data, aad(id, kind, vendor))
		if e != nil {
			fail()
			return
		}
		download(plain)
		return
	}
	v := taxView{Guide: render.AumDrafting() && acct.AllowsAum(), PriorYear: time.Now().In(config.BusinessLocation(ctx, time.UTC)).Year() - 1, Classes: taxClasses, Oath: oath, Statements: statements}
	var blob []byte
	err = tx.QueryRow(ctx, "SELECT id,payload FROM tax_records WHERE workspace_id=$1 AND kind='profile' ORDER BY id DESC LIMIT 1", ws).Scan(&v.Revision, &blob)
	if err == nil {
		plain, e := h.box.Open(nil, nil, blob, aad(v.Revision, "profile", 0))
		if e != nil || json.Unmarshal(plain, &v.P) != nil || !v.P.valid() {
			fail()
			return
		}
	} else if err != pgx.ErrNoRows {
		fail()
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			if r.ParseMultipartForm(6<<20) != nil {
				bad()
				return
			}
			defer r.MultipartForm.RemoveAll()
		} else if r.ParseForm() != nil {
			bad()
			return
		}
		get := func(k string) string { return strings.TrimSpace(r.PostForm.Get(k)) }
		kind := get("action")
		var vendor int64
		var source any
		var data []byte
		switch kind {
		case "profile", "signed", "preview":
			if get("revision") != strconv.FormatInt(v.Revision, 10) {
				bad()
				return
			}
			if kind == "profile" {
				tin := get("tin")
				if tin == "" && get("type") == v.P.Kind && get("name") == v.P.Name {
					tin = v.P.TIN
				}
				p := taxProfile{get("name"), get("dba"), get("address"), get("city"), get("class"), get("type"), tin, get("status"), get("signer")}
				if !p.valid() {
					bad()
					return
				}
				data, err = json.Marshal(p)
			} else {
				if v.Revision == 0 {
					bad()
					return
				}
				stamp := ""
				if kind == "signed" {
					if get("confirm") != "yes" || get("signature") != v.P.Signer || get("review") != "yes" {
						bad()
						return
					}
					source = v.Revision
					stamp = time.Now().UTC().Format(time.RFC3339)
				}
				data, err = v.P.pdf(stamp)
				if err == nil && kind == "preview" {
					download(data)
					return
				}
			}
		case "requested", "received":
			vendor, err = strconv.ParseInt(get("vendor"), 10, 64)
			if err != nil || vendor <= 0 || tx.QueryRow(ctx, "SELECT id FROM suppliers WHERE workspace_id=$1 AND id=$2 AND archived_at IS NULL FOR SHARE", ws, vendor).Scan(&vendor) != nil {
				bad()
				return
			}
			if kind == "received" {
				f, header, e := r.FormFile("file")
				if e != nil {
					bad()
					return
				}
				defer f.Close()
				if header.Size > 5<<20 {
					bad()
					return
				}
				var buf bytes.Buffer
				if _, e = buf.ReadFrom(f); e != nil || !bytes.HasPrefix(buf.Bytes(), []byte("%PDF-")) || !bytes.Contains(buf.Bytes(), []byte("%%EOF")) {
					bad()
					return
				}
				data = buf.Bytes()
			}
		default:
			bad()
			return
		}
		var id int64
		if err != nil || tx.QueryRow(ctx, "SELECT nextval('tax_records_id_seq')").Scan(&id) != nil {
			fail()
			return
		}
		encrypted := h.box.Seal(nil, nil, data, aad(id, kind, vendor))
		_, err = tx.Exec(ctx, "INSERT INTO tax_records(id,workspace_id,actor,supplier_id,kind,source,payload) VALUES($1,$2,$3,NULLIF($4::bigint,0),$5,$6,$7) ON CONFLICT(workspace_id,source) DO NOTHING", id, ws, acct.User.ID, vendor, kind, source, encrypted)
		if err != nil || tx.Commit(ctx) != nil {
			fail()
			return
		}
		http.Redirect(w, r, "/settings/tax-forms", 303)
		return
	}
	rows, err := tx.Query(ctx, `SELECT s.id,s.name,coalesce(t.kind,'missing'),coalesce(to_char(t.created_at,'YYYY-MM-DD'),''),s.email,coalesce(d.id,0)
 FROM suppliers s LEFT JOIN LATERAL (SELECT kind,created_at FROM tax_records WHERE workspace_id=s.workspace_id AND supplier_id=s.id ORDER BY id DESC LIMIT 1)t ON true
 LEFT JOIN LATERAL (SELECT id FROM tax_records WHERE workspace_id=s.workspace_id AND supplier_id=s.id AND kind='received' ORDER BY id DESC LIMIT 1)d ON true
 WHERE s.workspace_id=$1 AND s.archived_at IS NULL ORDER BY lower(s.name)`, ws)
	if err != nil {
		fail()
		return
	}
	v.Vendors, err = pgx.CollectRows(rows, pgx.RowToStructByPos[taxRow])
	if err != nil {
		fail()
		return
	}
	rows, err = tx.Query(ctx, "SELECT id,source,to_char(created_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI') FROM tax_records WHERE workspace_id=$1 AND kind='signed' ORDER BY id DESC", ws)
	if err != nil {
		fail()
		return
	}
	for rows.Next() {
		var row taxRow
		if rows.Scan(&row.Document, &row.ID, &row.Date) != nil {
			fail()
			return
		}
		v.Signed = v.Signed || row.ID == v.Revision
		v.History = append(v.History, row)
	}
	if rows.Err() != nil {
		fail()
		return
	}
	if v.Revision == 0 {
		v.P.DBA = acct.Workspace.Name
	} else {
		v.P.TIN = "•••••" + v.P.TIN[5:]
	}
	var page bytes.Buffer
	if taxPage.Execute(&page, v) != nil {
		fail()
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page.Bytes())
}
