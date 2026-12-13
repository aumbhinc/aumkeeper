package render

import "html/template"

// FeaturePage is a public page about one part of AumKeeper (orders,
// products, customers or staff): the problem it solves, what changes,
// and the details.
type FeaturePage struct {
	Slug            string
	Name            string
	Icon            template.HTML // inner SVG paths, 24x24 stroke icon
	MetaTitle       string
	MetaDescription string
	Headline        string
	Lead            string
	Mock            FeatureMock
	Workflow        *IndustryWorkflow

	ProblemIntro  string
	Problems      []FeaturePoint
	BenefitsTitle string
	Benefits      []FeaturePoint
	Details       []FeaturePoint
	FAQ           []FeaturePoint
	Others        []FeatureLink
	Closing       string
}

// IndustryWorkflow introduces a public demo and free tool for one industry.
type IndustryWorkflow struct {
	Title, Description, ToolLabel string
}

// FeaturePoint is a title with a sentence or two under it.
type FeaturePoint struct{ Title, Body string }

// FeatureMock is the small example card under a feature page's headline.
type FeatureMock struct {
	Title string
	Big   string
	Rows  []FeatureMockRow
}

// FeatureMockRow is one line of the example card. TagKind is one of the
// landing page tag styles: ok, part, late or train.
type FeatureMockRow struct {
	Label, Value, Tag, TagKind string
	Strong                     bool
}

// FeatureLink points from one feature page to another.
type FeatureLink struct {
	Slug, Name, Line string
	Icon             template.HTML
}
