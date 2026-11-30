package pixels

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestOCRSubprocessAndCoordinates(t *testing.T) {
	directory := t.TempDir()
	sourceFile := filepath.Join(directory, "main.go")
	source := `package main
import "os"
func main(){_,_ = os.Stdout.WriteString(os.Getenv("GAMETRAIL_TEST_TSV"))}`
	if err := os.WriteFile(sourceFile, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	name := "tesseract"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	command := exec.Command("go", "build", "-o", filepath.Join(directory, name), sourceFile)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build fake OCR: %v %s", err, output)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 100, 50))); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"bytes": imageBytes.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	tsv := "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
		"5\t1\t1\t1\t1\t1\t20\t10\t40\t20\t80\tHello\n" +
		"5\t1\t1\t1\t1\t2\t60\t10\t30\t20\t90\tWorld\n" +
		"5\t1\t1\t1\t1\t3\t0\t0\t1\t1\t74\tNoise\n"
	expected := []ocrWord{{"Hello", .4, .4, .4, .4}, {"World", .75, .4, .3, .4}}
	for _, testCase := range []struct{ name, newline string }{{"LF", "\n"}, {"WindowsCRLF", "\r\n"}} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("GAMETRAIL_TEST_TSV", strings.ReplaceAll(tsv, "\n", testCase.newline))
			got, err := New().OCR(context.Background(), raw)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatalf("OCR words and boxes: got %#v, want %#v", got, expected)
			}
		})
	}
}
