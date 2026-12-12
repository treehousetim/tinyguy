package printers

import (
	"bytes"
	"image"
	"image/jpeg"
	"regexp"
	"strconv"
	"testing"
)

func testJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestJPEGToPDF(t *testing.T) {
	jpg := testJPEG(t, image.NewRGBA(image.Rect(0, 0, 2550, 3300))) // letter at 300 dpi
	pdf, err := JPEGToPDF(jpg, 300)
	if err != nil {
		t.Fatal(err)
	}
	s := string(pdf)
	for _, want := range []string{"%PDF-1.4\n", "/MediaBox [0 0 612.00 792.00]", "/Width 2550 /Height 3300",
		"/ColorSpace /DeviceRGB", "/Filter /DCTDecode", "trailer\n<< /Size 6 /Root 1 0 R >>"} {
		if !bytes.Contains(pdf, []byte(want)) {
			t.Fatalf("no %q", want)
		}
	}
	if !bytes.Contains(pdf, jpg) {
		t.Fatal("the JPEG isn't in the PDF as it is")
	}
	if !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
		t.Fatal("no end-of-file marker")
	}
	// every xref offset points at its object, and startxref at the xref table
	m := regexp.MustCompile(`startxref\n(\d+)\n`).FindStringSubmatch(s)
	x, _ := strconv.Atoi(m[1])
	if !bytes.HasPrefix(pdf[x:], []byte("xref\n0 6\n")) {
		t.Fatal("startxref is off")
	}
	offs := regexp.MustCompile(`(\d{10}) 00000 n `).FindAllStringSubmatch(s[x:], -1)
	if len(offs) != 5 {
		t.Fatal(len(offs))
	}
	for i, o := range offs {
		n, _ := strconv.Atoi(o[1])
		if !bytes.HasPrefix(pdf[n:], []byte(strconv.Itoa(i+1)+" 0 obj\n")) {
			t.Fatalf("object %d offset is off", i+1)
		}
	}
}

func TestJPEGToPDFGrayAndNotJPEG(t *testing.T) {
	pdf, err := JPEGToPDF(testJPEG(t, image.NewGray(image.Rect(0, 0, 150, 150))), 150)
	if err != nil || !bytes.Contains(pdf, []byte("/ColorSpace /DeviceGray")) || !bytes.Contains(pdf, []byte("/MediaBox [0 0 72.00 72.00]")) {
		t.Fatal(err)
	}
	if _, err := JPEGToPDF([]byte("%PDF-1.3\nnot a jpeg"), 300); err == nil || err.Error() != "the scanner sent something that isn't a JPEG" {
		t.Fatal(err)
	}
}
