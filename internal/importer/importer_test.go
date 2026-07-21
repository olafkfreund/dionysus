package importer

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func TestConvertPPTXToMarkdown(t *testing.T) {
	// 1. Create an in-memory mock PPTX ZIP archive
	buf := new(bytes.Buffer)
	zipWriter := zip.NewWriter(buf)

	// Add slide 1 xml
	slide1Content := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
	<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">
		<p:cSld>
			<p:spTree>
				<p:sp>
					<p:txBody>
						<a:p>
							<a:r>
								<a:t>Introduction to Cloud-Slides</a:t>
							</a:r>
						</a:p>
					</p:txBody>
				</p:sp>
			</p:spTree>
		</p:cSld>
	</p:sld>`

	f1, err := zipWriter.Create("ppt/slides/slide1.xml")
	if err != nil {
		t.Fatalf("failed to create zip file slide1: %v", err)
	}
	_, err = f1.Write([]byte(slide1Content))
	if err != nil {
		t.Fatalf("failed to write zip file slide1: %v", err)
	}

	// Add slide 2 xml
	slide2Content := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
	<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">
		<p:cSld>
			<p:spTree>
				<p:sp>
					<p:txBody>
						<a:p>
							<a:r>
								<a:t>Key Features</a:t>
							</a:r>
						</a:p>
						<a:p>
							<a:r>
								<a:t>Easy to run</a:t>
							</a:r>
						</a:p>
						<a:p>
							<a:r>
								<a:t>Pure Go</a:t>
							</a:r>
						</a:p>
					</p:txBody>
				</p:sp>
			</p:spTree>
		</p:cSld>
	</p:sld>`

	f2, err := zipWriter.Create("ppt/slides/slide2.xml")
	if err != nil {
		t.Fatalf("failed to create zip file slide2: %v", err)
	}
	_, err = f2.Write([]byte(slide2Content))
	if err != nil {
		t.Fatalf("failed to write zip file slide2: %v", err)
	}

	// Close ZIP writer to finalize zip structure
	err = zipWriter.Close()
	if err != nil {
		t.Fatalf("failed to close zip writer: %v", err)
	}

	// 2. Parse the mock PPTX zip into Markdown
	size := int64(buf.Len())
	readerAt := bytes.NewReader(buf.Bytes())

	markdown, err := ConvertPPTXToMarkdown(readerAt, size)
	if err != nil {
		t.Fatalf("ConvertPPTXToMarkdown failed: %v", err)
	}

	// 3. Verify output markdown
	if !strings.Contains(markdown, "## Introduction to Cloud-Slides") {
		t.Errorf("expected header '## Introduction to Cloud-Slides', got: %s", markdown)
	}
	if !strings.Contains(markdown, "## Key Features") {
		t.Errorf("expected header '## Key Features', got: %s", markdown)
	}
	if !strings.Contains(markdown, "- Easy to run") {
		t.Errorf("expected list item '- Easy to run', got: %s", markdown)
	}
	if !strings.Contains(markdown, "- Pure Go") {
		t.Errorf("expected list item '- Pure Go', got: %s", markdown)
	}
	if !strings.Contains(markdown, "---") {
		t.Errorf("expected slide separator '---', got: %s", markdown)
	}
}

func TestExtractGoogleSlideID(t *testing.T) {
	url1 := "https://docs.google.com/presentation/d/1XyZ29-abcdef_12345/edit#slide=id.g10"
	id, err := ExtractGoogleSlideID(url1)
	if err != nil {
		t.Fatalf("failed to extract Google slide ID: %v", err)
	}
	if id != "1XyZ29-abcdef_12345" {
		t.Errorf("expected ID '1XyZ29-abcdef_12345', got '%s'", id)
	}

	url2 := "invalid-url"
	_, err = ExtractGoogleSlideID(url2)
	if err == nil {
		t.Errorf("expected error for invalid Google Slides URL, got nil")
	}
}
