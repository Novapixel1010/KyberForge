// Package about holds the project details shown on the web UI's About page.
//
// The text and links live in about.json next to this file and are compiled
// into the binary with go:embed, so they can only be changed at build time:
// edit about.json and rebuild (go build, make, or docker build).
package about

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed about.json
var raw []byte

// Link is one entry in the About page's link list.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Info is the project panel on the About page.
type Info struct {
	Title     string `json:"title"`
	Paragraph string `json:"paragraph"`
	Links     []Link `json:"links"`
}

var info = parse(raw)

func parse(b []byte) Info {
	var i Info
	if err := json.Unmarshal(b, &i); err != nil {
		// A broken about.json must not stop the server; show nothing instead.
		return Info{}
	}
	links := i.Links[:0]
	for _, l := range i.Links {
		u := strings.TrimSpace(l.URL)
		// Only http(s) and mailto links are rendered.
		if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "mailto:") {
			if strings.TrimSpace(l.Label) == "" {
				l.Label = u
			}
			l.URL = u
			links = append(links, l)
		}
	}
	i.Links = links
	return i
}

// Get returns the embedded project details.
func Get() Info { return info }
