// Package badtable registers routes from a table the scan cannot read.
package badtable

import (
	"net/http"

	goahttp "goa.design/goa/v3/http"
)

func paths(n int) []string {
	switch n {
	case 0:
		return nil
	default:
		return []string{"/a"}
	}
}

func Attach(mux goahttp.Muxer) {
	for _, p := range paths(1) {
		mux.Handle(http.MethodGet, p, func(http.ResponseWriter, *http.Request) {})
	}
}
