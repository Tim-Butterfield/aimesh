// Package httpident holds how aimesh identifies itself to hosted APIs: the app attribution OpenRouter
// lists traffic under and the User-Agent every request carries. Every place aimesh builds an
// httpapi adapter applies Options, so the values live here and nowhere else.
package httpident

import (
	"github.com/Tim-Butterfield/aimesh/internal/buildinfo"
	"github.com/Tim-Butterfield/modelcall/httpapi"
)

// Attribution is the app attribution aimesh sends to a recipe that declares one (OpenRouter).
var Attribution = httpapi.Attribution{
	Referer: "https://github.com/Tim-Butterfield/aimesh",
	Title:   "aimesh",
}

// UserAgent returns "aimesh/<version>", the version being the toolchain-stamped tag of the build or
// "dev" when the build carries none.
func UserAgent() string {
	v := "dev"
	if f, ok := buildinfo.Read(); ok {
		v = f.Version
	}
	return "aimesh/" + v
}

// Options returns the httpapi options every aimesh adapter construction applies.
func Options() []httpapi.Option {
	return []httpapi.Option{httpapi.WithAttribution(Attribution), httpapi.WithUserAgent(UserAgent())}
}
