package ssh

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func TestDetectProtocol(t *testing.T) {
	cases := map[string]Protocol{
		"xterm-kitty":    ProtoKitty,
		"xterm-ghostty":  ProtoKitty,
		"xterm-256color": ProtoHalfBlock,
		"screen":         ProtoHalfBlock,
		"":               ProtoHalfBlock,
	}
	for term, want := range cases {
		if got := DetectProtocol(term); got != want {
			t.Errorf("DetectProtocol(%q) = %v, want %v", term, got, want)
		}
	}
}

func TestExtractImageURLs(t *testing.T) {
	md := "# Title\n![a](http://x/1.png)\ntext\n<img src=\"http://x/2.jpg\">\n![dup](http://x/1.png)"
	got := ExtractImageURLs(md)
	if len(got) != 2 || got[0] != "http://x/1.png" || got[1] != "http://x/2.jpg" {
		t.Fatalf("got %v", got)
	}
}

func TestStripImages(t *testing.T) {
	out := StripImages("keep ![a](u.png) this <img src='v.jpg'> end")
	if strings.Contains(out, "u.png") || strings.Contains(out, "v.jpg") {
		t.Errorf("images not stripped: %q", out)
	}
	if !strings.Contains(out, "keep") || !strings.Contains(out, "end") {
		t.Errorf("text lost: %q", out)
	}
}

// TestHalfBlockEncode renders a 2x4 red image and checks it produces truecolor
// half-block output with the red foreground color.
func TestHalfBlockEncode(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{255, 0, 0, 255})
		}
	}
	out := RenderImage(img, ProtoHalfBlock, 10, 10)
	if !strings.Contains(out, "\x1b[38;2;255;0;0m") {
		t.Errorf("expected red truecolor fg in output, got %q", out)
	}
	if !strings.Contains(out, "▀") {
		t.Error("expected half-block glyph in output")
	}
}

func TestKittyAndITermEncode(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	k := RenderImage(img, ProtoKitty, 10, 10)
	if !strings.HasPrefix(k, "\x1b_Ga=T,f=100,") {
		t.Errorf("kitty envelope missing: %q", k[:min(20, len(k))])
	}
	it := RenderImage(img, ProtoITerm2, 10, 10)
	if !strings.HasPrefix(it, "\x1b]1337;File=inline=1;") {
		t.Errorf("iterm2 envelope missing: %q", it[:min(20, len(it))])
	}
	if RenderImage(img, ProtoOff, 10, 10) != "" {
		t.Error("ProtoOff should render nothing")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
