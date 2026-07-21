package importer

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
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
	Sp []Sp `xml:"sp"`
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
		slideMD, err := parseSlideFile(f)
		if err != nil {
			return "", fmt.Errorf("failed to parse slide %d: %w", num, err)
		}
		mdSlides = append(mdSlides, slideMD)
	}

	// Join with slide separators
	return strings.Join(mdSlides, "\n\n---\n\n"), nil
}

func parseSlideFile(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()

	var sld SlideXML
	decoder := xml.NewDecoder(rc)
	if err := decoder.Decode(&sld); err != nil {
		return "", err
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
		return "", nil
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

	return strings.Join(mdParts, "\n"), nil
}
