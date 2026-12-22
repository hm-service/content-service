package blob

import "testing"

func TestParseThumbnailSpec(t *testing.T) {
	valid := map[string]ThumbnailSpec{
		"384x216q45":    {Raw: "384x216q45", Width: 384, Height: 216, Quality: 45},
		"1x1q1":         {Raw: "1x1q1", Width: 1, Height: 1, Quality: 1},
		"2048x2048q100": {Raw: "2048x2048q100", Width: 2048, Height: 2048, Quality: 100},
		"100x100q45":    {Raw: "100x100q45", Width: 100, Height: 100, Quality: 45},
	}
	for raw, want := range valid {
		got, ok := ParseThumbnailSpec(raw)
		if !ok || got != want {
			t.Errorf("ParseThumbnailSpec(%q) = (%+v, %v), want (%+v, true)", raw, got, ok, want)
		}
	}

	invalid := []string{
		"100x100", "q45", "100xq45", "q45x100x100", "100X100q45", "100x100q45extra",
		"0100x100q45", "100x0100q45", "100x100q045", "0x100q45", "100x0q45", "100x100q0",
		"2049x100q1", "100x2049q1", "100x100q101", "10000x100q45", "100x100q1000",
		"-100x100q45", "100x+100q45", "100x 100q45", "  ", "", "100x100q45\n",
	}
	for _, raw := range invalid {
		if _, ok := ParseThumbnailSpec(raw); ok {
			t.Errorf("ParseThumbnailSpec(%q) accepted, want rejected", raw)
		}
	}
}
