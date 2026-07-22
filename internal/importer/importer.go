package importer

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/oauth2"
)

// Slide XML parsing structures
type SlideXML struct {
	XMLName xml.Name `xml:"sld"`
	CSld    CSld     `xml:"cSld"`
}

type CSld struct {
	SpTree SpTree `xml:"spTree"`
}

type SpTree struct {
	Sp  []Sp  `xml:"sp"`
	Pic []Pic `xml:"pic"`
}

type Sp struct {
	TxBody *TxBody `xml:"txBody"`
}

type TxBody struct {
	P []P `xml:"p"`
}

type P struct {
	R []R `xml:"r"`
}

type R struct {
	T string `xml:"t"`
}

// Pic is a <p:pic> picture element; its blip references embedded image bytes by
// relationship id, resolved via the slide's .rels file.
type Pic struct {
	BlipFill struct {
		Blip Blip `xml:"blip"`
	} `xml:"blipFill"`
}

type Blip struct {
	Embed  string `xml:"embed,attr"` // r:embed -> raster (or EMF fallback for icons)
	ExtLst struct {
		Ext []struct {
			// Modern PowerPoint icons embed a crisp SVG alongside the EMF fallback.
			SVGBlip struct {
				Embed string `xml:"embed,attr"`
			} `xml:"svgBlip"`
		} `xml:"ext"`
	} `xml:"extLst"`
}

// rID returns the relationship id to use, preferring the SVG icon when present.
func (b Blip) rID() string {
	for _, e := range b.ExtLst.Ext {
		if e.SVGBlip.Embed != "" {
			return e.SVGBlip.Embed
		}
	}
	return b.Embed
}

// relationships models a slideN.xml.rels file (rId -> target media path).
type relationships struct {
	Rels []struct {
		ID     string `xml:"Id,attr"`
		Target string `xml:"Target,attr"`
	} `xml:"Relationship"`
}

// ExtractGoogleSlideID parses a Google Slides URL to get the presentation ID
func ExtractGoogleSlideID(urlStr string) (string, error) {
	// Pattern: docs.google.com/presentation/d/([a-zA-Z0-9-_]+)
	re := regexp.MustCompile(`docs\.google\.com/presentation/d/([a-zA-Z0-9-_]+)`)
	matches := re.FindStringSubmatch(urlStr)
	if len(matches) < 2 {
		return "", fmt.Errorf("invalid Google Slides URL")
	}
	return matches[1], nil
}

// FetchGoogleSlidesAsPPTX downloads a Google Slide deck as PPTX using an optional OAuth2 token
func FetchGoogleSlidesAsPPTX(ctx context.Context, slideID string, token *oauth2.Token) (io.ReadCloser, error) {
	url := fmt.Sprintf("https://docs.google.com/presentation/d/%s/export/pptx", slideID)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}

	if token != nil && token.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	}

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("failed to download google slides, status code: %d", resp.StatusCode)
	}

	return resp.Body, nil
}

// ConvertPPTXToMarkdown reads a PPTX file and converts it into Markdown slides separated by "---"
func ConvertPPTXToMarkdown(readerAt io.ReaderAt, size int64) (string, error) {
	r, err := zip.NewReader(readerAt, size)
	if err != nil {
		return "", fmt.Errorf("failed to open zip reader: %w", err)
	}

	// Index every zip entry so slides can resolve their .rels and media files.
	files := make(map[string]*zip.File, len(r.File))
	for _, f := range r.File {
		files[f.Name] = f
	}

	// 1. Find all slide files in zip: ppt/slides/slide[0-9]+.xml
	slideFiles := make(map[int]*zip.File)
	re := regexp.MustCompile(`^ppt/slides/slide([0-9]+)\.xml$`)

	for _, f := range r.File {
		matches := re.FindStringSubmatch(f.Name)
		if len(matches) == 2 {
			var num int
			_, err := fmt.Sscanf(matches[1], "%d", &num)
			if err == nil {
				slideFiles[num] = f
			}
		}
	}

	if len(slideFiles) == 0 {
		return "", fmt.Errorf("no slides found in PPTX file")
	}

	// Sort slide numbers
	var nums []int
	for n := range slideFiles {
		nums = append(nums, n)
	}
	sort.Ints(nums)

	var mdSlides []string

	for _, num := range nums {
		f := slideFiles[num]
		text, rIDs, err := parseSlideFile(f)
		if err != nil {
			return "", fmt.Errorf("failed to parse slide %d: %w", num, err)
		}

		// Resolve each picture reference to embedded image bytes and append it as
		// a self-contained data-URI markdown image (renders in web and SSH).
		rels := loadRels(files[relsPath(f.Name)])
		var images []string
		for _, rid := range rIDs {
			target := rels[rid]
			if target == "" {
				continue
			}
			mediaPath := path.Clean(path.Join(path.Dir(f.Name), target))
			uri, err := imageDataURI(files[mediaPath])
			if err != nil {
				continue // unsupported format (EMF/WMF) or missing/oversized
			}
			images = append(images, "![]("+uri+")")
		}

		slideMD := text
		for _, img := range images {
			slideMD += "\n\n" + img
		}
		mdSlides = append(mdSlides, slideMD)
	}

	// Join with slide separators
	return strings.Join(mdSlides, "\n\n---\n\n"), nil
}

// relsPath maps ppt/slides/slide1.xml -> ppt/slides/_rels/slide1.xml.rels
func relsPath(slidePath string) string {
	return path.Join(path.Dir(slidePath), "_rels", path.Base(slidePath)+".rels")
}

// loadRels parses a .rels file into an rId -> target map.
func loadRels(f *zip.File) map[string]string {
	m := map[string]string{}
	if f == nil {
		return m
	}
	rc, err := f.Open()
	if err != nil {
		return m
	}
	defer rc.Close()
	var rels relationships
	if xml.NewDecoder(rc).Decode(&rels) == nil {
		for _, r := range rels.Rels {
			m[r.ID] = r.Target
		}
	}
	return m
}

// imageDataURI reads an image zip entry and returns a base64 data URI, or an error
// for unsupported formats (EMF/WMF have no browser-renderable form) or oversized files.
func imageDataURI(f *zip.File) (string, error) {
	if f == nil {
		return "", fmt.Errorf("media not found")
	}
	mime := mimeForExt(path.Ext(f.Name))
	if mime == "" {
		return "", fmt.Errorf("unsupported image format: %s", f.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, 8<<20)) // 8 MB cap per image
	if err != nil {
		return "", err
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

func mimeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".svg":
		return "image/svg+xml"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	}
	return "" // emf, wmf, tiff, etc. - not renderable without conversion
}

// parseSlideFile extracts the slide's text (as markdown lines) and the relationship
// ids of any pictures it references.
func parseSlideFile(f *zip.File) (string, []string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", nil, err
	}
	defer rc.Close()

	var sld SlideXML
	decoder := xml.NewDecoder(rc)
	if err := decoder.Decode(&sld); err != nil {
		return "", nil, err
	}

	var rIDs []string
	for _, pic := range sld.CSld.SpTree.Pic {
		if id := pic.BlipFill.Blip.rID(); id != "" {
			rIDs = append(rIDs, id)
		}
	}

	var allLines []string

	// Loop shapes inside the shape tree
	for _, sp := range sld.CSld.SpTree.Sp {
		if sp.TxBody == nil {
			continue
		}

		for _, p := range sp.TxBody.P {
			var paraText []string
			for _, r := range p.R {
				if r.T != "" {
					paraText = append(paraText, r.T)
				}
			}
			fullPara := strings.TrimSpace(strings.Join(paraText, ""))
			if fullPara != "" {
				allLines = append(allLines, fullPara)
			}
		}
	}

	if len(allLines) == 0 {
		return "", rIDs, nil
	}

	var mdParts []string
	for i, line := range allLines {
		if i == 0 {
			// First line of the slide is the header
			if !strings.HasPrefix(line, "#") {
				mdParts = append(mdParts, "## "+line)
			} else {
				mdParts = append(mdParts, line)
			}
		} else {
			// Subsequent lines are bullet points or standard lines
			if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") && !strings.HasPrefix(line, "#") {
				mdParts = append(mdParts, "- "+line)
			} else {
				mdParts = append(mdParts, line)
			}
		}
	}

	return strings.Join(mdParts, "\n"), rIDs, nil
}
