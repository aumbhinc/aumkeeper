package prospectimport

import (
	_ "embed"
	"encoding/json"
)

//go:embed testdata/delfina.json
var delfinaJSON []byte

// DelfinaDraft is the reviewed Delfina's Kitchen draft from issue #866. Its
// historical prices are reference only and are never made active prices.
func DelfinaDraft() (Draft, error) {
	var d Draft
	if err := json.Unmarshal(delfinaJSON, &d); err != nil {
		return Draft{}, err
	}
	return d, d.Validate()
}
