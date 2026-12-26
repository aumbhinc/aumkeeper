package handlers

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// AddStaffHandler serves the add staff form (/addstaff).
type AddStaffHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService
}

func NewAddStaffHandler(renderer *render.Renderer, staffService *services.StaffService) *AddStaffHandler {
	return &AddStaffHandler{Renderer: renderer, StaffService: staffService}
}

func (h *AddStaffHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, _ := AccountFrom(r.Context())
	canPay := acct.CanManagePay()
	switch r.Method {
	case http.MethodGet:
		renderStaffForm(h.Renderer, w, r, http.StatusOK, staffFormPage{canPay: canPay}, render.FormData{}, nil)

	case http.MethodPost:
		staff, form, errs := staffFromForm(r, canPay, domain.Staff{})
		staff.WorkspaceID = workspaceID(r)
		staff.RequestKey = staffFormKey(r)
		if errs == nil {
			created, err := h.StaffService.CreateStaff(r.Context(), staff)
			if err == nil {
				// Never log the full record: it contains personal information.
				log.Printf("✅ Staff created: id=%d code=%s", created.ID, created.EmployeeCode)
				target := fmt.Sprintf("/staffs?msg=added&staff=%d", created.ID)
				if r.PostFormValue("then") == "another" {
					target = "/addstaff?msg=added"
				}
				http.Redirect(w, r, target, http.StatusSeeOther)
				return
			}
			errs = formErrors(err, "create")
		}
		renderStaffForm(h.Renderer, w, r, statusFor(errs), staffFormPage{canPay: canPay}, form, errs)

	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// EditStaffHandler serves /staffs/{id}/edit (GET shows the form, POST
// saves it) and POST /staffs/{id}/delete.
type EditStaffHandler struct {
	Renderer     *render.Renderer
	StaffService *services.StaffService
}

func NewEditStaffHandler(renderer *render.Renderer, staffService *services.StaffService) *EditStaffHandler {
	return &EditStaffHandler{Renderer: renderer, StaffService: staffService}
}

func (h *EditStaffHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	saved, err := h.StaffService.GetStaff(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrStaffNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ GetStaff error:", err)
		http.Error(w, "Staff member could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}

	acct, _ := AccountFrom(r.Context())
	canPay := acct.CanManagePay()
	page := staffFormPage{staff: &saved, canDelete: acct.CanManageTeam(), canPay: canPay}

	switch {
	case strings.HasSuffix(r.URL.Path, "/delete") && r.Method == http.MethodPost:
		h.delete(w, r, page)

	case strings.HasSuffix(r.URL.Path, "/edit") && r.Method == http.MethodGet:
		var errs map[string]string
		switch r.URL.Query().Get("err") {
		case "history":
			errs = map[string]string{"form": "This staff member has time clock history, so they can't be deleted. Set their status to Inactive instead."}
		case "forbidden":
			errs = map[string]string{"form": "Only the workspace owner or an admin can delete staff."}
		}
		renderStaffForm(h.Renderer, w, r, http.StatusOK, page, formDataFrom(saved), errs)

	case strings.HasSuffix(r.URL.Path, "/edit") && r.Method == http.MethodPost:
		staff, form, errs := staffFromForm(r, canPay, saved)
		staff.ID, staff.WorkspaceID = saved.ID, saved.WorkspaceID
		staff.OpenedVersion = openedVersion(form.Version)
		if errs == nil {
			_, err := h.StaffService.UpdateStaff(r.Context(), staff)
			if err == nil {
				log.Printf("✅ Staff updated: id=%d", saved.ID)
				http.Redirect(w, r, "/staffs?msg=updated", http.StatusSeeOther)
				return
			}
			if errors.Is(err, services.ErrEditConflict) {
				if latest, err := h.StaffService.GetStaff(r.Context(), saved.WorkspaceID, saved.ID); err == nil {
					typed := staffDifferences(services.NormalizedStaff(staff), latest, canPay)
					if len(typed) == 0 {
						// Already saved, as after a double tap on Save.
						http.Redirect(w, r, "/staffs?msg=updated", http.StatusSeeOther)
						return
					}
					page.staff = &latest
					shown := formDataFrom(latest)
					shown.Typed = typed
					renderStaffForm(h.Renderer, w, r, http.StatusConflict, page, shown, map[string]string{"form": fmt.Sprintf(staleSaveMsg, "staff member")})
					return
				}
			}
			errs = formErrors(err, "update")
		}
		renderStaffForm(h.Renderer, w, r, statusFor(errs), page, form, errs)

	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *EditStaffHandler) delete(w http.ResponseWriter, r *http.Request, page staffFormPage) {
	editURL := fmt.Sprintf("/staffs/%d/edit", page.staff.ID)
	if !page.canDelete {
		http.Redirect(w, r, editURL+"?err=forbidden", http.StatusSeeOther)
		return
	}
	err := h.StaffService.DeleteStaff(r.Context(), page.staff.WorkspaceID, page.staff.ID)
	switch {
	case errors.Is(err, services.ErrStaffHasTimeEntries):
		http.Redirect(w, r, editURL+"?err=history", http.StatusSeeOther)
	case errors.Is(err, services.ErrStaffNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ DeleteStaff error:", err)
		http.Error(w, "Staff member could not be deleted. Please try again.", http.StatusInternalServerError)
	default:
		log.Printf("✅ Staff deleted: id=%d", page.staff.ID)
		http.Redirect(w, r, "/staffs?msg=deleted", http.StatusSeeOther)
	}
}

// staffFormPage says which form is shown: staff is nil when adding.
type staffFormPage struct {
	staff     *domain.Staff
	canDelete bool
	canPay    bool
}

func renderStaffForm(rd *render.Renderer, w http.ResponseWriter, r *http.Request, status int, page staffFormPage, form render.FormData, errs map[string]string) {
	view := render.StaffFormView{
		Action:      "/addstaff",
		States:      services.USStates,
		Frequencies: frequencyOptions(),
		CanPay:      page.canPay,
	}
	title, desc := "Add Staff", "Create employee onboarding record"
	if page.staff == nil {
		// A form with an error keeps its key, so sending it again is still
		// the same form.
		if view.FormKey = staffFormKey(r); view.FormKey == "" {
			view.FormKey = newFormToken()
		}
		view.Added = r.Method == http.MethodGet && r.URL.Query().Get("msg") == "added"
	}
	if page.staff != nil {
		view.Editing = true
		view.ID = page.staff.ID
		view.EmployeeCode = page.staff.EmployeeCode
		view.Action = fmt.Sprintf("/staffs/%d/edit", page.staff.ID)
		view.CanDelete = page.canDelete
		title, desc = "Edit Staff", "Update "+strings.TrimSpace(page.staff.FirstName+" "+page.staff.LastName)+"'s record"
	}
	if page.staff != nil && page.canPay {
		view.PhotoURL = fmt.Sprintf("/performance/staff/%d/photo?v=%d", page.staff.ID, time.Now().UnixMilli())
	}
	if msg, ok := photoErrors[r.URL.Query().Get("err")]; ok && errs["form"] == "" {
		errs = map[string]string{"form": msg}
	}
	if len(errs) > 0 && errs["form"] == "" {
		errs["form"] = "Please fix the highlighted fields."
	}
	rd.RenderStatus(w, status, "addstaff", &render.RenderData{
		Account:     accountFor(r),
		Title:       title,
		Description: desc,
		Page:        "addstaff",
		FormData:    form,
		Errors:      errs,
		StaffForm:   view,
	})
}

// staffFormKey is the posted one-time key, or "" when it is missing or
// malformed. A page opened before a deploy has none and still saves.
func staffFormKey(r *http.Request) string {
	k := r.PostFormValue("formKey")
	if len(k) < 16 || len(k) > 64 {
		return ""
	}
	return k
}

// staffFromForm reads the posted form. It returns the staff record, the
// raw values to show again, and errors for numbers that do not parse.
// Pay (wage, dependents, frequency) is read only when canPay is set. For
// anyone else, which includes members, the current record's pay is kept,
// so a save cannot blank or change what they never saw.
func staffFromForm(r *http.Request, canPay bool, current domain.Staff) (domain.Staff, render.FormData, map[string]string) {
	if err := r.ParseForm(); err != nil {
		return domain.Staff{}, render.FormData{}, map[string]string{"form": "Invalid form submission."}
	}
	form := render.FormData{
		FirstName:        r.PostFormValue("firstName"),
		MiddleName:       r.PostFormValue("middleName"),
		LastName:         r.PostFormValue("lastName"),
		Role:             r.PostFormValue("role"),
		Email:            r.PostFormValue("email"),
		PhoneNumber:      r.PostFormValue("phoneNumber"),
		Street:           r.PostFormValue("street"),
		City:             r.PostFormValue("city"),
		State:            r.PostFormValue("state"),
		ZipCode:          r.PostFormValue("zipCode"),
		DependentClaims:  strings.TrimSpace(r.PostFormValue("dependentClaims")),
		Wage:             strings.TrimSpace(r.PostFormValue("wage")),
		PaymentFrequency: r.PostFormValue("paymentFrequency"),
		Comments:         r.PostFormValue("comments"),
		Status:           r.PostFormValue("status"),
		Version:          r.PostFormValue("version"),
	}
	staff := domain.Staff{
		FirstName:        form.FirstName,
		MiddleName:       form.MiddleName,
		LastName:         form.LastName,
		Role:             form.Role,
		Email:            form.Email,
		PhoneNumber:      form.PhoneNumber,
		Street:           form.Street,
		City:             form.City,
		State:            form.State,
		ZipCode:          form.ZipCode,
		PaymentFrequency: form.PaymentFrequency,
		Comments:         form.Comments,
		Status:           form.Status,
	}

	// Numbers are parsed strictly: a typo must be reported, never saved
	// as 0 (a $0 wage would flow into payroll).
	errs := map[string]string{}
	if canPay {
		if v, ok := parseCount(form.DependentClaims); ok {
			staff.DependentClaims = v
		} else {
			errs["dependentClaims"] = "Enter a whole number of 0 or more"
		}
		if typed, err := typedMoney(r, form.Wage); err != nil {
			errs["wage"] = err.Error()
		} else if v, ok := parseMoney(typed); ok {
			staff.Wage = v
		} else {
			errs["wage"] = "Enter an amount such as 18.50"
		}
		if staff.Wage > 0 && strings.TrimSpace(form.PaymentFrequency) == "" {
			errs["paymentFrequency"] = "Choose how this wage is paid, such as Hourly."
		}
	} else {
		// Ignore whatever was posted for pay and keep the stored values.
		staff.DependentClaims = current.DependentClaims
		staff.Wage = current.Wage
		staff.PaymentFrequency = current.PaymentFrequency
		form.DependentClaims = strconv.Itoa(current.DependentClaims)
		form.Wage = strconv.FormatFloat(current.Wage, 'f', 2, 64)
		form.PaymentFrequency = current.PaymentFrequency
	}
	if len(errs) == 0 {
		return staff, form, nil
	}

	// Also report the other fields' problems, so everything can be fixed
	// in one go.
	if verrs := services.ValidateStaff(staff); verrs != nil {
		for k, v := range verrs {
			if _, set := errs[k]; !set {
				errs[k] = v
			}
		}
	}
	return staff, form, errs
}

const saveFailed = "The staff record could not be saved. Please try again."

// formErrors turns a service error into messages for the form.
func formErrors(err error, action string) map[string]string {
	var se services.StaffErrors
	if errors.As(err, &se) {
		return map[string]string(se)
	}
	log.Printf("❌ staff %s error: %v", action, err)
	return map[string]string{"form": saveFailed}
}

// statusFor is 500 when saving failed, 422 for problems with the input.
func statusFor(errs map[string]string) int {
	if errs["form"] == saveFailed {
		return http.StatusInternalServerError
	}
	return http.StatusUnprocessableEntity
}

func frequencyOptions() []render.Option {
	out := make([]render.Option, len(services.PaymentFrequencies))
	for i, f := range services.PaymentFrequencies {
		out[i] = render.Option{Value: f.Value, Label: f.Label}
	}
	return out
}

// formDataFrom fills the edit form from a saved record. A pay frequency
// stored with no wage was never chosen: older releases saved "monthly" for
// everyone. It is left blank, so whoever enters the wage has to choose it.
func formDataFrom(staff domain.Staff) render.FormData {
	if staff.Wage == 0 {
		staff.PaymentFrequency = ""
	}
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
		DependentClaims:  strconv.Itoa(staff.DependentClaims),
		Wage:             strconv.FormatFloat(staff.Wage, 'f', 2, 64),
		PaymentFrequency: staff.PaymentFrequency,
		Comments:         staff.Comments,
		Status:           staff.Status,
		Version:          formVersion(staff.UpdatedAt),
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

// payAllowed reports whether the signed-in account may see pay. Unlike
// canManage it fails closed: a request with no account sees no pay.
func payAllowed(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return ok && acct.CanManagePay()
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

// photoErrors explains a failed photo upload from the staff edit page.
var photoErrors = map[string]string{
	"photo-large":   "Photos can be up to 5 MB. Choose a smaller one.",
	"photo-missing": "Choose a photo to upload.",
	"photo-type":    "Choose a JPEG, PNG, GIF or WebP photo.",
}
