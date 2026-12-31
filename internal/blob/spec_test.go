package blob

import "testing"

func TestParseThumbnailSpec(t *testing.T) {
	valid := map[string]ThumbnailSpec{
		"384x216@45":    {Raw: "384x216@45", Width: 384, Height: 216, Quality: 45},
		"1x1@1":         {Raw: "1x1@1", Width: 1, Height: 1, Quality: 1},
		"2048x2048@100": {Raw: "2048x2048@100", Width: 2048, Height: 2048, Quality: 100},
		"100x100@45":    {Raw: "100x100@45", Width: 100, Height: 100, Quality: 45},
	}
	for raw, want := range valid {
		got, ok := ParseThumbnailSpec(raw)
		if !ok || got != want {
			t.Errorf("ParseThumbnailSpec(%q) = (%+v, %v), want (%+v, true)", raw, got, ok, want)
		}
	}

	invalid := []string{
		"100x100q45", "100x100", "@45", "100x@45", "@45x100x100", "100X100@45", "100x100@45extra",
		"0100x100@45", "100x0100@45", "100x100@045", "0x100@45", "100x0@45", "100x100@0",
		"2049x100@1", "100x2049@1", "100x100@101", "10000x100@45", "100x100@1000",
		"-100x100@45", "100x+100@45", "100x 100@45", "  ", "", "100x100@45\n",
	}
	for _, raw := range invalid {
		if _, ok := ParseThumbnailSpec(raw); ok {
			t.Errorf("ParseThumbnailSpec(%q) accepted, want rejected", raw)
		}
	}
}
