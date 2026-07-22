package ssh

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Terminal image rendering for the SSH presenter, dependency-free (Go stdlib only).
//
// Three output modes:
//   - Kitty graphics protocol (Kitty, Ghostty): real pixels.
//   - iTerm2 inline images protocol (iTerm2, WezTerm): real pixels.
//   - Half-block truecolor (ANY 24-bit terminal): a colored approximation using
//     the upper-half-block glyph, two vertical pixels per character cell. This is
//     the universal fallback and integrates cleanly with Bubble Tea because it is
//     just ordinary colored text.
type Protocol int

const (
	ProtoHalfBlock Protocol = iota
	ProtoKitty
	ProtoITerm2
	ProtoOff
)

func (p Protocol) String() string {
	switch p {
	case ProtoKitty:
		return "kitty (real pixels)"
	case ProtoITerm2:
		return "iterm2 (real pixels)"
	case ProtoOff:
		return "off (text only)"
	default:
		return "blocks (universal)"
	}
}

// Next cycles through the protocols for the manual toggle key.
func (p Protocol) Next() Protocol { return (p + 1) % 4 }

// DetectProtocol picks a default from the client's TERM. Only Kitty/Ghostty are
// reliably identifiable over SSH (TERM is forwarded via the PTY request); everything
// else defaults to the universal half-block renderer, which the user can override.
func DetectProtocol(term string) Protocol {
	t := strings.ToLower(term)
	if strings.Contains(t, "kitty") || strings.Contains(t, "ghostty") {
		return ProtoKitty
	}
	return ProtoHalfBlock
}

var (
	mdImgRe   = regexp.MustCompile(`!\[[^\]]*\]\(\s*([^)\s]+)`)
	htmlImgRe = regexp.MustCompile(`(?i)<img[^>]+src=["']([^"']+)["']`)
)

// ExtractImageURLs returns image URLs referenced in a slide's markdown, in order,
// deduplicated.
func ExtractImageURLs(md string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(matches [][]string) {
		for _, m := range matches {
			u := strings.TrimSpace(m[1])
			if u != "" && !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	add(mdImgRe.FindAllStringSubmatch(md, -1))
	add(htmlImgRe.FindAllStringSubmatch(md, -1))
	return out
}

var (
	mdImgStripRe   = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	htmlImgStripRe = regexp.MustCompile(`(?i)<img[^>]*>`)
)

// StripImages removes image markdown/HTML so the text renderer does not also print
// the raw URLs; the images themselves are rendered separately.
func StripImages(md string) string {
	md = mdImgStripRe.ReplaceAllString(md, "")
	md = htmlImgStripRe.ReplaceAllString(md, "")
	return md
}

type cachedImage struct {
	img image.Image
	err error
}

// imgCache memoizes fetch+decode results (success and failure) so View(), which
// runs on every render, does not re-fetch over the network each frame.
// ponytail: unbounded map; fine for a self-hosted single-node presenter. Add an
// LRU cap if decks ever reference thousands of distinct images.
var imgCache sync.Map // key: baseDir "|" url -> cachedImage

// LoadImage fetches and decodes an image from an http(s) URL or a local path
// (resolved against baseDir when relative). Results are cached. Size is capped.
// ponytail: the first render of an image slide fetches synchronously (bounded by
// the 12s HTTP timeout); a tea.Cmd prefetch would remove that one-time stall.
func LoadImage(url, baseDir string) (image.Image, error) {
	key := baseDir + "|" + url
	if v, ok := imgCache.Load(key); ok {
		c := v.(cachedImage)
		return c.img, c.err
	}
	img, err := loadImageUncached(url, baseDir)
	imgCache.Store(key, cachedImage{img, err})
	return img, err
}

func loadImageUncached(url, baseDir string) (image.Image, error) {
	// data:<mime>;base64,<data> - e.g. images imported from PPTX.
	if strings.HasPrefix(url, "data:") {
		i := strings.Index(url, ",")
		if i < 0 || !strings.Contains(url[:i], "base64") {
			return nil, fmt.Errorf("unsupported data URI")
		}
		raw, err := base64.StdEncoding.DecodeString(url[i+1:])
		if err != nil {
			return nil, err
		}
		img, _, err := image.Decode(bytes.NewReader(raw))
		return img, err
	}

	var rc io.ReadCloser
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		client := &http.Client{Timeout: 12 * time.Second}
		resp, err := client.Get(url)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			resp.Body.Close()
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		rc = resp.Body
	} else {
		p := url
		if !filepath.IsAbs(p) && baseDir != "" {
			p = filepath.Join(baseDir, p)
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		rc = f
	}
	defer rc.Close()
	img, _, err := image.Decode(io.LimitReader(rc, 25<<20)) // 25 MB cap
	return img, err
}

// RenderImage encodes img for the given protocol, fitting within maxCols columns
// and maxRows character rows.
func RenderImage(img image.Image, proto Protocol, maxCols, maxRows int) string {
	if maxCols < 1 {
		maxCols = 1
	}
	if maxRows < 1 {
		maxRows = 1
	}
	switch proto {
	case ProtoKitty:
		return kittyEncode(fitPNG(img, maxCols, maxRows))
	case ProtoITerm2:
		return iterm2Encode(fitPNG(img, maxCols, maxRows), maxCols)
	case ProtoOff:
		return ""
	default:
		return halfBlockEncode(img, maxCols, maxRows)
	}
}

// halfBlockEncode renders the image as truecolor upper-half-blocks: each cell packs
// two vertical pixels (top = foreground, bottom = background of the same glyph).
func halfBlockEncode(img image.Image, maxCols, maxRows int) string {
	b := img.Bounds()
	iw, ih := b.Dx(), b.Dy()
	if iw == 0 || ih == 0 {
		return ""
	}
	// A character cell is roughly twice as tall as wide, so one cell covers
	// 1 pixel across and 2 down. Fit the image into maxCols x (maxRows*2) pixels.
	scale := math.Min(float64(maxCols)/float64(iw), float64(maxRows*2)/float64(ih))
	cols := int(float64(iw) * scale)
	rows := int(float64(ih)*scale) / 2
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	scaled := scaleNearest(img, cols, rows*2)
	var sb strings.Builder
	for row := 0; row < rows; row++ {
		for col := 0; col < cols; col++ {
			tr, tg, tb := rgb(scaled.At(col, row*2))
			br, bg, bb := rgb(scaled.At(col, row*2+1))
			fmt.Fprintf(&sb, "\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀", tr, tg, tb, br, bg, bb)
		}
		sb.WriteString("\x1b[0m\n")
	}
	return sb.String()
}

// fitPNG downscales the image to roughly the target cell area (cells are ~10x20 px)
// and encodes PNG bytes for the pixel protocols. Downscaling keeps escape sizes sane.
func fitPNG(img image.Image, maxCols, maxRows int) []byte {
	b := img.Bounds()
	iw, ih := b.Dx(), b.Dy()
	targetW := maxCols * 10
	targetH := maxRows * 20
	scale := math.Min(math.Min(float64(targetW)/float64(iw), float64(targetH)/float64(ih)), 1.0)
	w := int(float64(iw) * scale)
	h := int(float64(ih) * scale)
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	var src image.Image = img
	if scale < 1.0 {
		src = scaleNearest(img, w, h)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, src)
	return buf.Bytes()
}

func iterm2Encode(pngBytes []byte, cols int) string {
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	return fmt.Sprintf("\x1b]1337;File=inline=1;width=%d;preserveAspectRatio=1:%s\x07\n", cols, b64)
}

func kittyEncode(pngBytes []byte) string {
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	const chunk = 4096
	var sb strings.Builder
	for i := 0; i < len(b64); i += chunk {
		end := i + chunk
		if end > len(b64) {
			end = len(b64)
		}
		more := 0
		if end < len(b64) {
			more = 1
		}
		if i == 0 {
			fmt.Fprintf(&sb, "\x1b_Ga=T,f=100,m=%d;%s\x1b\\", more, b64[i:end])
		} else {
			fmt.Fprintf(&sb, "\x1b_Gm=%d;%s\x1b\\", more, b64[i:end])
		}
	}
	sb.WriteString("\n")
	return sb.String()
}

// scaleNearest resamples src to w x h using nearest-neighbor (stdlib only).
func scaleNearest(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	for y := 0; y < h; y++ {
		sy := b.Min.Y + y*b.Dy()/h
		for x := 0; x < w; x++ {
			sx := b.Min.X + x*b.Dx()/w
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func rgb(c interface{ RGBA() (r, g, b, a uint32) }) (int, int, int) {
	r, g, b, _ := c.RGBA()
	return int(r >> 8), int(g >> 8), int(b >> 8)
}
