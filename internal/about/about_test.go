package about

import "testing"

func TestEmbeddedAboutParses(t *testing.T) {
	i := Get()
	if i.Paragraph == "" || len(i.Links) == 0 {
		t.Fatalf("embedded about.json should have a paragraph and links: %+v", i)
	}
}

func TestParseFiltersUnsafeLinks(t *testing.T) {
	i := parse([]byte(`{"paragraph":"p","links":[{"label":"x","url":"javascript:alert(1)"},{"url":"https://a.example"},{"label":"m","url":"mailto:a@b.c"}]}`))
	if len(i.Links) != 2 || i.Links[0].Label != "https://a.example" || i.Links[1].URL != "mailto:a@b.c" {
		t.Fatalf("links = %+v", i.Links)
	}
	if got := parse([]byte("{not json")); got.Paragraph != "" || got.Links != nil {
		t.Fatalf("bad json should yield empty info: %+v", got)
	}
}
