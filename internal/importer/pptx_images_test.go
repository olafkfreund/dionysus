package importer

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

// buildPPTX assembles a minimal in-memory .pptx (only the parts the importer reads):
// one slide with a title, a PNG picture, and an SVG "icon" referenced via svgBlip.
func buildPPTX(t *testing.T) []byte {
	t.Helper()
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{10, 20, 30, 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	slideXML := `<?xml version="1.0"?>
<p:sld xmlns:p="p" xmlns:a="a" xmlns:r="r" xmlns:asvg="asvg">
  <p:cSld><p:spTree>
    <p:sp><p:txBody><a:p><a:r><a:t>Hello Title</a:t></a:r></a:p></p:txBody></p:sp>
    <p:pic><p:blipFill><a:blip r:embed="rId1"/></p:blipFill></p:pic>
    <p:pic><p:blipFill><a:blip r:embed="rId2">
      <a:extLst><a:ext><asvg:svgBlip r:embed="rId3"/></a:ext></a:extLst>
    </a:blip></p:blipFill></p:pic>
  </p:spTree></p:cSld>
</p:sld>`

	relsXML := `<?xml version="1.0"?>
<Relationships xmlns="rel">
  <Relationship Id="rId1" Target="../media/image1.png"/>
  <Relationship Id="rId2" Target="../media/image2.emf"/>
  <Relationship Id="rId3" Target="../media/image3.svg"/>
</Relationships>`

	files := map[string][]byte{
		"ppt/slides/slide1.xml":            []byte(slideXML),
		"ppt/slides/_rels/slide1.xml.rels": []byte(relsXML),
		"ppt/media/image1.png":             pngBuf.Bytes(),
		"ppt/media/image2.emf":             []byte("EMF-fallback-bytes"),
		"ppt/media/image3.svg":             []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`),
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestConvertPPTXExtractsImages(t *testing.T) {
	data := buildPPTX(t)
	md, err := ConvertPPTXToMarkdown(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("convert: %v", err)
	}

	if !strings.Contains(md, "Hello Title") {
		t.Errorf("text not imported:\n%s", md)
	}
	// The plain picture -> PNG data URI.
	if !strings.Contains(md, "![](data:image/png;base64,") {
		t.Errorf("PNG picture not embedded as data URI:\n%s", md)
	}
	// The icon prefers its SVG blip (rId3 -> image3.svg), NOT the EMF fallback (rId2).
	if !strings.Contains(md, "![](data:image/svg+xml;base64,") {
		t.Errorf("SVG icon not embedded (should prefer svgBlip over EMF):\n%s", md)
	}
	if strings.Contains(md, ".emf") || strings.Contains(md, "EMF-fallback") {
		t.Errorf("EMF fallback should be skipped in favor of SVG:\n%s", md)
	}
}
