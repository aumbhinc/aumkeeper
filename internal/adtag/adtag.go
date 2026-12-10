// Package adtag renders the Google Ads tag on public pages and the sign-up
// conversion event, so the ad campaign can learn which clicks become
// businesses. Nothing is rendered until GOOGLE_ADS_TAG_ID is set.
//
//	GOOGLE_ADS_TAG_ID        e.g. AW-123456789 (Google Ads > Goals > Conversions > Tag setup)
//	GOOGLE_ADS_SIGNUP_LABEL  the sign-up conversion's label, e.g. AbC-D_efG-h12_34-567
package adtag

import (
	"html/template"
	"os"
	"regexp"
	"strings"
)

var (
	tagIDPattern = regexp.MustCompile(`^AW-[0-9]{6,15}$`)
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
)

// TagID is the configured Google Ads tag id, or "" when unset or malformed.
func TagID() string {
	id := strings.TrimSpace(os.Getenv("GOOGLE_ADS_TAG_ID"))
	if !tagIDPattern.MatchString(id) {
		return ""
	}
	return id
}

func signupLabel() string {
	l := strings.TrimSpace(os.Getenv("GOOGLE_ADS_SIGNUP_LABEL"))
	if !labelPattern.MatchString(l) {
		return ""
	}
	return l
}

// Tag loads the Google tag. It goes in the <head> of public pages, so the
// ad click is remembered until the visitor signs up.
func Tag() template.HTML {
	id := TagID()
	if id == "" {
		return ""
	}
	// id is validated above, so it is safe to place in markup and script.
	return template.HTML(`<script async src="https://www.googletagmanager.com/gtag/js?id=` + id + `"></script>` +
		`<script>window.dataLayer=window.dataLayer||[];function gtag(){dataLayer.push(arguments)}gtag("js",new Date());gtag("config","` + id + `");</script>`)
}

// SignupConversion loads the tag and reports one sign-up conversion. It goes
// only on the first dashboard visit after a business is created.
func SignupConversion() template.HTML {
	id, label := TagID(), signupLabel()
	if id == "" || label == "" {
		return ""
	}
	return Tag() + template.HTML(`<script>gtag("event","conversion",{send_to:"`+id+`/`+label+`"});</script>`)
}
