package handlers

import (
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type AddStaffHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService
}

func NewAddStaffHandler(
	renderer *render.Renderer,
	staffService *services.StaffService,
) *AddStaffHandler {
	return &AddStaffHandler{
		Renderer:     renderer,
		StaffService: staffService,
	}
}

func (h *AddStaffHandler) ServeHTTP(
	w http.ResponseWriter,
	r *http.Request,
) {
	switch r.Method {

	case http.MethodGet:

		log.Println("🟢 GET /addstaff")

		h.Renderer.OK(w, "addstaff", &render.RenderData{
			Title:       "Add Staff",
			Description: "Create employee onboarding record",
			Page:        "addstaff",
			FormData:    render.FormData{},
			Errors:      map[string]string{},
		})
		return

	case http.MethodPost:

		log.Println("🔥 POST /addstaff HIT")

		if err := r.ParseForm(); err != nil {
			log.Println("❌ ParseForm error:", err)

			h.renderError(
				w,
				"Invalid form submission",
				domain.Staff{},
			)
			return
		}

		staff := domain.Staff{
			WorkspaceID: workspaceID(r),
			FirstName:   r.FormValue("firstName"),
			MiddleName:  r.FormValue("middleName"),
			LastName:    r.FormValue("lastName"),
			Role:        r.FormValue("role"),

			Email:       r.FormValue("email"),
			PhoneNumber: r.FormValue("phoneNumber"),

			Street:  r.FormValue("street"),
			City:    r.FormValue("city"),
			State:   r.FormValue("state"),
			ZipCode: r.FormValue("zipCode"),

			SSN: r.FormValue("ssn"),

			PaymentFrequency: r.FormValue("paymentFrequency"),
			Comments:         r.FormValue("comments"),
		}

		// Numbers are parsed strictly: a typo must be reported, never
		// saved as 0 (a $0 wage would flow into payroll).
		rawDependents := strings.TrimSpace(r.FormValue("dependentClaims"))
		rawWage := strings.TrimSpace(r.FormValue("wage"))
		fieldErrs := map[string]string{}

		if v, ok := parseCount(rawDependents); ok {
			staff.DependentClaims = v
		} else {
			fieldErrs["dependentClaims"] = "Enter a whole number of 0 or more"
		}
		if v, ok := parseMoney(rawWage); ok {
			staff.Wage = v
		} else {
			fieldErrs["wage"] = "Enter an amount such as 18.50"
		}

		if len(fieldErrs) > 0 {
			fd := formDataFrom(staff)
			fd.DependentClaims = rawDependents
			fd.Wage = rawWage
			fieldErrs["form"] = "Please fix the highlighted fields."
			h.Renderer.OK(w, "addstaff", &render.RenderData{
				Title:       "Add Staff",
				Description: fieldErrs["form"],
				Page:        "addstaff",
				FormData:    fd,
				Errors:      fieldErrs,
			})
			return
		}

		log.Printf("📩 Staff submission received (role=%s)", staff.Role)

		created, err := h.StaffService.CreateStaff(
			r.Context(),
			staff,
		)

		if err != nil {
			log.Println(
				"❌ StaffService.CreateStaff error:",
				err,
			)

			h.renderError(
				w,
				err.Error(),
				staff,
			)
			return
		}

		// Never log the full record: it contains SSN and other PII.
		log.Printf("✅ Staff created: id=%d code=%s", created.ID, created.EmployeeCode)

		http.Redirect(
			w,
			r,
			"/staffs",
			http.StatusSeeOther,
		)
		return

	default:
		http.Error(
			w,
			"Method Not Allowed",
			http.StatusMethodNotAllowed,
		)
	}
}

func (h *AddStaffHandler) renderError(
	w http.ResponseWriter,
	msg string,
	staff domain.Staff,
) {
	h.Renderer.OK(w, "addstaff", &render.RenderData{
		Title:       "Add Staff",
		Description: msg,
		Page:        "addstaff",

		FormData: formDataFrom(staff),

		Errors: map[string]string{
			"form": msg,
		},
	})
}

func formDataFrom(staff domain.Staff) render.FormData {
	return render.FormData{
		FirstName:        staff.FirstName,
		MiddleName:       staff.MiddleName,
		LastName:         staff.LastName,
		Role:             staff.Role,
		Email:            staff.Email,
		PhoneNumber:      staff.PhoneNumber,
		Street:           staff.Street,
		City:             staff.City,
		State:            staff.State,
		ZipCode:          staff.ZipCode,
		SSN:              staff.SSN,
		DependentClaims:  strconv.Itoa(staff.DependentClaims),
		Wage:             strconv.FormatFloat(staff.Wage, 'f', 2, 64),
		PaymentFrequency: staff.PaymentFrequency,
		Comments:         staff.Comments,
	}
}

// parseCount parses a non-negative whole number; "" means 0.
func parseCount(s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	v, err := strconv.Atoi(s)
	return v, err == nil && v >= 0
}

// parseMoney parses a non-negative amount such as "18.50" or "$18.50";
// "" means 0.
func parseMoney(s string) (float64, bool) {
	s = strings.TrimPrefix(s, "$")
	if s == "" {
		return 0, true
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && v >= 0 && !math.IsInf(v, 0) && !math.IsNaN(v)
}
