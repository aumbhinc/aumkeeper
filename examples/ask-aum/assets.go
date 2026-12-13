// Package askdemo contains only the browser assets shared with the practice shop.
package askdemo

import _ "embed"

//go:embed index.html
var Page []byte

//go:embed app.js
var App []byte

//go:embed invoice.js
var Invoice []byte
