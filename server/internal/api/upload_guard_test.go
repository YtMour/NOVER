package api

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var validPNGHead = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}

func TestInspectUploadKind(t *testing.T) {
	longName := strings.Repeat("a", 300) + ".png"
	cases := []struct {
		name       string
		fileName   string
		head       []byte
		wantKind   string
		wantReason string
	}{
		{name: "png", fileName: "screenshot.png", head: validPNGHead, wantKind: uploadKindPNG},
		{name: "png with uppercase extension", fileName: "SCREENSHOT.PNG", head: validPNGHead, wantKind: uploadKindPNG},
		{name: "jpeg", fileName: "photo.jpeg", head: []byte{0xff, 0xd8, 0xff, 0xe0}, wantKind: uploadKindJPEG},
		{name: "jpg alias", fileName: "photo.jpg", head: []byte{0xff, 0xd8, 0xff, 0xe1}, wantKind: uploadKindJPEG},
		{name: "pdf", fileName: "invoice.pdf", head: []byte("%PDF-1.7\n"), wantKind: uploadKindPDF},
		{name: "txt ignores magic", fileName: "notes.txt", head: []byte("MZ not a real executable"), wantKind: uploadKindTXT},
		{name: "empty txt", fileName: "empty.txt", head: nil, wantKind: uploadKindTXT},
		{name: "zip local header", fileName: "bundle.zip", head: []byte("PK\x03\x04rest"), wantKind: uploadKindZIP},
		{name: "empty zip signature", fileName: "empty.zip", head: []byte("PK\x05\x06"), wantKind: uploadKindZIP},
		{name: "spoofed png", fileName: "screenshot.png", head: []byte("plain text pretending to be a screenshot"), wantReason: "magic_mismatch"},
		{name: "spoofed jpeg", fileName: "photo.jpg", head: []byte("<svg></svg>"), wantReason: "magic_mismatch"},
		{name: "spoofed pdf", fileName: "invoice.pdf", head: []byte("<!DOCTYPE html>"), wantReason: "magic_mismatch"},
		{name: "spoofed zip", fileName: "bundle.zip", head: []byte("plain text"), wantReason: "magic_mismatch"},
		{name: "empty png", fileName: "empty.png", head: nil, wantReason: "empty_file"},
		{name: "short png head", fileName: "short.png", head: []byte{0x89, 'P'}, wantReason: "magic_mismatch"},
		{name: "unsupported extension", fileName: "payload.exe", head: []byte("MZ"), wantReason: "unsupported_extension"},
		{name: "missing extension", fileName: "payload", head: []byte("data"), wantReason: "unsupported_extension"},
		{name: "very long name still classified", fileName: longName, head: []byte("text"), wantReason: "magic_mismatch"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			kind, err := inspectUploadKind(testCase.fileName, testCase.head)
			if testCase.wantReason == "" {
				if err != nil {
					t.Fatalf("inspectUploadKind() error = %v, want kind %q", err, testCase.wantKind)
				}
				if kind != testCase.wantKind {
					t.Fatalf("inspectUploadKind() = %q, want %q", kind, testCase.wantKind)
				}
				return
			}
			if err == nil {
				t.Fatalf("inspectUploadKind() = %q, want an error", kind)
			}
			var mismatch *uploadTypeMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("error %v is not an uploadTypeMismatchError", err)
			}
			if mismatch.Reason != testCase.wantReason {
				t.Fatalf("reason = %q, want %q", mismatch.Reason, testCase.wantReason)
			}
			if !errors.Is(err, errUploadTypeMismatch) {
				t.Fatal("mismatch error does not unwrap to errUploadTypeMismatch")
			}
		})
	}
}

func TestWriteUploadGuardErrorMapsContract(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
		wantBody string
	}{
		{
			name:     "magic mismatch is 415",
			err:      &uploadTypeMismatchError{Extension: ".png", Kind: uploadKindPNG, Reason: "magic_mismatch"},
			wantCode: `"code":"upload_type_mismatch"`,
			wantBody: "does not match its extension",
		},
		{
			name:     "unsupported extension is 415",
			err:      &uploadTypeMismatchError{Extension: ".exe", Reason: "unsupported_extension"},
			wantCode: `"code":"upload_type_mismatch"`,
			wantBody: "PNG, JPEG, PDF, TXT, or ZIP",
		},
		{
			name:     "unsafe archive is 400",
			err:      &uploadArchiveError{Reason: "it contains a parent-directory (..) entry"},
			wantCode: `"code":"upload_archive_rejected"`,
			wantBody: "parent-directory",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			if !writeUploadGuardError(recorder, testCase.err) {
				t.Fatal("writeUploadGuardError() did not handle a guard error")
			}
			wantStatus := http.StatusUnsupportedMediaType
			var archiveErr *uploadArchiveError
			if errors.As(testCase.err, &archiveErr) {
				wantStatus = http.StatusBadRequest
			}
			if recorder.Code != wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, wantStatus)
			}
			body := recorder.Body.String()
			if !strings.Contains(body, testCase.wantCode) || !strings.Contains(body, testCase.wantBody) {
				t.Fatalf("body = %s, want code %s and message %q", body, testCase.wantCode, testCase.wantBody)
			}
		})
	}

	recorder := httptest.NewRecorder()
	if writeUploadGuardError(recorder, errors.New("disk exploded")) {
		t.Fatal("non-guard error should not be handled")
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("non-guard error wrote a body: %s", recorder.Body.String())
	}
}

func TestValidateZipArchiveAcceptsSafeArchives(t *testing.T) {
	path := writeZipFixture(t, []zipFixtureEntry{
		{Name: "readme.txt", Data: []byte("hello")},
		{Name: "docs/guide.pdf", Data: []byte("%PDF-1.7 fixture")},
		{Name: "assets/logo.png", Data: validPNGHead},
	})
	if err := validateZipArchive(path); err != nil {
		t.Fatalf("validateZipArchive() error = %v", err)
	}
	if err := validateZipReaderFromFile(path); err != nil {
		t.Fatalf("validateZipReader() error = %v", err)
	}

	empty := writeZipFixture(t, nil)
	if err := validateZipArchive(empty); err != nil {
		t.Fatalf("empty archive error = %v", err)
	}
}

func TestValidateZipArchiveRejectsUnsafeEntries(t *testing.T) {
	cases := []struct {
		name       string
		entries    []zipFixtureEntry
		wantReason string
	}{
		{name: "parent directory", entries: []zipFixtureEntry{{Name: "../evil.txt", Data: []byte("x")}}, wantReason: "parent-directory"},
		{name: "nested parent directory", entries: []zipFixtureEntry{{Name: "docs/../../evil.txt", Data: []byte("x")}}, wantReason: "parent-directory"},
		{name: "absolute path", entries: []zipFixtureEntry{{Name: "/etc/passwd", Data: []byte("x")}}, wantReason: "absolute path"},
		{name: "drive qualified path", entries: []zipFixtureEntry{{Name: "C:/Windows/evil.txt", Data: []byte("x")}}, wantReason: "drive-qualified"},
		{name: "backslash path", entries: []zipFixtureEntry{{Name: `dir\evil.txt`, Data: []byte("x")}}, wantReason: "backslash"},
		{name: "symbolic link", entries: []zipFixtureEntry{{Name: "link", Data: nil, Mode: os.ModeSymlink | 0o777}}, wantReason: "symbolic link"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			path := writeZipFixture(t, testCase.entries)
			err := validateZipArchive(path)
			if err == nil {
				t.Fatal("validateZipArchive() accepted an unsafe archive")
			}
			if !errors.Is(err, errUploadArchiveRejected) {
				t.Fatalf("error %v does not unwrap to errUploadArchiveRejected", err)
			}
			if !strings.Contains(err.Error(), testCase.wantReason) {
				t.Fatalf("error = %q, want reason %q", err.Error(), testCase.wantReason)
			}
			// Rejections must not echo the archive entry name back to the client.
			if strings.Contains(err.Error(), "evil") || strings.Contains(err.Error(), "/etc/passwd") {
				t.Fatalf("error leaks an entry name: %q", err.Error())
			}
		})
	}
}

func TestValidateZipArchiveRejectsCompressionBomb(t *testing.T) {
	path := writeZipFixture(t, []zipFixtureEntry{
		{Name: "bomb.bin", Data: bytes.Repeat([]byte{0}, 1<<20)},
	})
	err := validateZipArchive(path)
	if err == nil {
		t.Fatal("validateZipArchive() accepted a high-ratio entry")
	}
	if !strings.Contains(err.Error(), "compression ratio") {
		t.Fatalf("error = %q, want a compression ratio rejection", err.Error())
	}
}

func TestValidateZipArchiveRejectsUnreadableArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fake.zip")
	if err := os.WriteFile(path, []byte("this is not a zip archive"), 0o640); err != nil {
		t.Fatal(err)
	}
	err := validateZipArchive(path)
	if err == nil {
		t.Fatal("validateZipArchive() accepted a corrupt archive")
	}
	if !errors.Is(err, errUploadArchiveRejected) || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateZipEntriesEnforcesLimits(t *testing.T) {
	many := make([]*zip.File, 0, uploadZipMaxEntries+1)
	many = append(many, syntheticZipEntry("only.txt", 1, 1))
	for index := 0; index < uploadZipMaxEntries; index++ {
		many = append(many, syntheticZipEntry("filler.txt", 0, 0))
	}

	cases := []struct {
		name       string
		entries    []*zip.File
		wantReason string
	}{
		{
			name:       "entry count over the limit",
			entries:    many,
			wantReason: "too many entries",
		},
		{
			name:       "entry expansion over 512 MiB",
			entries:    []*zip.File{syntheticZipEntry("big.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed+1)},
			wantReason: "512 MiB",
		},
		{
			name: "total expansion over 1 GiB",
			entries: []*zip.File{
				syntheticZipEntry("a.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed),
				syntheticZipEntry("b.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed),
				syntheticZipEntry("c.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed),
			},
			wantReason: "1 GiB",
		},
		{
			name: "entry ratio at the boundary is allowed",
			entries: []*zip.File{
				syntheticZipEntry("edge.txt", 1, uploadZipMaxEntryRatio),
				syntheticZipEntry("pad.bin", 1000, 1000),
			},
			wantReason: "",
		},
		{
			name:       "entry ratio over the limit",
			entries:    []*zip.File{syntheticZipEntry("bomb.txt", 1, uploadZipMaxEntryRatio+1)},
			wantReason: "compression ratio",
		},
		{
			name: "overall ratio over the limit",
			entries: []*zip.File{
				syntheticZipEntry("a.txt", 5, 1000),
				syntheticZipEntry("b.txt", 5, 1000),
			},
			wantReason: "overall compression ratio",
		},
		{
			name:       "zero compressed size with data",
			entries:    []*zip.File{syntheticZipEntry("stub.bin", 0, 10)},
			wantReason: "compression ratio",
		},
		{
			name:       "empty entry name",
			entries:    []*zip.File{syntheticZipEntry("", 1, 1)},
			wantReason: "empty name",
		},
		{
			name: "limits exactly reached are allowed",
			entries: []*zip.File{
				syntheticZipEntry("a.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed),
				syntheticZipEntry("b.bin", uploadZipMaxEntryUncompressed, uploadZipMaxEntryUncompressed),
			},
			wantReason: "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := validateZipEntries(testCase.entries)
			if testCase.wantReason == "" {
				if err != nil {
					t.Fatalf("validateZipEntries() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("validateZipEntries() accepted an unsafe archive")
			}
			if !strings.Contains(err.Error(), testCase.wantReason) {
				t.Fatalf("error = %q, want reason %q", err.Error(), testCase.wantReason)
			}
		})
	}
}

func TestInspectAssetKind(t *testing.T) {
	webpHead := append([]byte("RIFF\x24\x00\x00\x00WEBP"), []byte("VP8 ")...)
	tarHead := make([]byte, 300)
	copy(tarHead[257:], []byte("ustar\x0000"))
	cases := []struct {
		name       string
		fileName   string
		head       []byte
		wantKind   string
		wantReason string
	}{
		{name: "png", fileName: "cover.png", head: validPNGHead, wantKind: assetKindPNG},
		{name: "jpeg", fileName: "cover.jpeg", head: []byte{0xff, 0xd8, 0xff, 0xe0}, wantKind: assetKindJPEG},
		{name: "webp", fileName: "cover.webp", head: webpHead, wantKind: assetKindWEBP},
		{name: "webp wrong container", fileName: "cover.webp", head: append([]byte("RIFF\x24\x00\x00\x00WAVE"), []byte("fmt ")...), wantReason: "magic_mismatch"},
		{name: "gif87a", fileName: "anim.gif", head: []byte("GIF87a...."), wantKind: assetKindGIF},
		{name: "gif89a", fileName: "anim.gif", head: []byte("GIF89a...."), wantKind: assetKindGIF},
		{name: "pdf", fileName: "manual.pdf", head: []byte("%PDF-1.7"), wantKind: assetKindPDF},
		{name: "plain text family", fileName: "readme.md", head: []byte("# release"), wantKind: assetKindText},
		{name: "csv", fileName: "codes.csv", head: []byte("code,used\n"), wantKind: assetKindText},
		{name: "json", fileName: "manifest.json", head: []byte(`{"a":1}`), wantKind: assetKindText},
		{name: "zip", fileName: "bundle.zip", head: []byte("PK\x03\x04"), wantKind: assetKindZip},
		{name: "apk is a zip", fileName: "app.apk", head: []byte("PK\x03\x04"), wantKind: assetKindZip},
		{name: "ipa is a zip", fileName: "app.ipa", head: []byte("PK\x03\x04"), wantKind: assetKindZip},
		{name: "whl is a zip", fileName: "pkg-1.0.whl", head: []byte("PK\x03\x04"), wantKind: assetKindZip},
		{name: "epub is a zip", fileName: "book.epub", head: []byte("PK\x03\x04"), wantKind: assetKindZip},
		{name: "empty zip", fileName: "empty.zip", head: []byte("PK\x05\x06"), wantKind: assetKindZip},
		{name: "7z", fileName: "bundle.7z", head: []byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}, wantKind: assetKind7z},
		{name: "7z spoofed", fileName: "bundle.7z", head: []byte("PK\x03\x04"), wantReason: "magic_mismatch"},
		{name: "rar4", fileName: "bundle.rar", head: []byte("Rar!\x1a\x07\x00"), wantKind: assetKindRAR},
		{name: "rar5", fileName: "bundle.rar", head: []byte("Rar!\x1a\x07\x01\x00"), wantKind: assetKindRAR},
		{name: "rar spoofed", fileName: "bundle.rar", head: []byte("PK\x03\x04"), wantReason: "magic_mismatch"},
		{name: "gzip", fileName: "bundle.tar.gz", head: []byte{0x1f, 0x8b, 0x08}, wantKind: assetKindGZ},
		{name: "gzip spoofed", fileName: "bundle.gz", head: []byte("PK\x03\x04"), wantReason: "magic_mismatch"},
		{name: "tar", fileName: "bundle.tar", head: tarHead, wantKind: assetKindTAR},
		{name: "tar spoofed", fileName: "bundle.tar", head: []byte("not a tar archive"), wantReason: "magic_mismatch"},
		{name: "exe", fileName: "setup.exe", head: []byte("MZ\x90\x00"), wantKind: assetKindEXE},
		{name: "exe spoofed", fileName: "setup.exe", head: []byte("PK\x03\x04"), wantReason: "magic_mismatch"},
		{name: "msi", fileName: "setup.msi", head: []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, wantKind: assetKindMSI},
		{name: "msi spoofed", fileName: "setup.msi", head: []byte("MZ\x90\x00"), wantReason: "magic_mismatch"},
		{name: "dmg has no signature", fileName: "app.dmg", head: []byte("koly"), wantKind: assetKindBinary},
		{name: "pkg has no signature", fileName: "app.pkg", head: []byte("xar!"), wantKind: assetKindBinary},
		{name: "powershell script", fileName: "install.ps1", head: []byte("Write-Host hi"), wantKind: assetKindScript},
		{name: "shell script", fileName: "install.sh", head: []byte("#!/bin/sh"), wantKind: assetKindScript},
		{name: "batch script", fileName: "install.bat", head: []byte("@echo off"), wantKind: assetKindScript},
		{name: "cmd script", fileName: "install.cmd", head: []byte("@echo off"), wantKind: assetKindScript},
		{name: "empty png", fileName: "empty.png", head: nil, wantReason: "empty_file"},
		{name: "html is not a delivery file", fileName: "page.html", head: []byte("<!doctype html>"), wantReason: "unsupported_asset_extension"},
		{name: "svg is not a delivery file", fileName: "logo.svg", head: []byte("<svg>"), wantReason: "unsupported_asset_extension"},
		{name: "js is not a delivery file", fileName: "app.js", head: []byte("alert(1)"), wantReason: "unsupported_asset_extension"},
		{name: "xhtml is not a delivery file", fileName: "page.xhtml", head: []byte("<html>"), wantReason: "unsupported_asset_extension"},
		{name: "unknown extension", fileName: "payload.bin", head: []byte("data"), wantReason: "unsupported_asset_extension"},
		{name: "missing extension", fileName: "payload", head: []byte("data"), wantReason: "unsupported_asset_extension"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			kind, err := inspectAssetKind(testCase.fileName, testCase.head)
			if testCase.wantReason == "" {
				if err != nil {
					t.Fatalf("inspectAssetKind() error = %v, want kind %q", err, testCase.wantKind)
				}
				if kind != testCase.wantKind {
					t.Fatalf("inspectAssetKind() = %q, want %q", kind, testCase.wantKind)
				}
				return
			}
			if err == nil {
				t.Fatalf("inspectAssetKind() = %q, want an error", kind)
			}
			var mismatch *uploadTypeMismatchError
			if !errors.As(err, &mismatch) {
				t.Fatalf("error %v is not an uploadTypeMismatchError", err)
			}
			if mismatch.Reason != testCase.wantReason {
				t.Fatalf("reason = %q, want %q", mismatch.Reason, testCase.wantReason)
			}
		})
	}
}

func TestWriteAssetUploadGuardErrorMapsContract(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "unknown extension is asset_type_unsupported",
			err:        &uploadTypeMismatchError{Extension: ".html", Reason: "unsupported_asset_extension"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantCode:   `"code":"asset_type_unsupported"`,
		},
		{
			name:       "content mismatch is upload_type_mismatch",
			err:        &uploadTypeMismatchError{Extension: ".exe", Kind: assetKindEXE, Reason: "magic_mismatch"},
			wantStatus: http.StatusUnsupportedMediaType,
			wantCode:   `"code":"upload_type_mismatch"`,
		},
		{
			name:       "unsafe archive is upload_archive_rejected",
			err:        &uploadArchiveError{Reason: "it contains a parent-directory (..) entry"},
			wantStatus: http.StatusBadRequest,
			wantCode:   `"code":"upload_archive_rejected"`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			if !writeAssetUploadGuardError(recorder, testCase.err) {
				t.Fatal("writeAssetUploadGuardError() did not handle a guard error")
			}
			if recorder.Code != testCase.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, testCase.wantStatus)
			}
			if body := recorder.Body.String(); !strings.Contains(body, testCase.wantCode) {
				t.Fatalf("body = %s, want %s", body, testCase.wantCode)
			}
		})
	}

	recorder := httptest.NewRecorder()
	if writeAssetUploadGuardError(recorder, errors.New("disk exploded")) {
		t.Fatal("non-guard error should not be handled")
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("non-guard error wrote a body: %s", recorder.Body.String())
	}
}

func TestValidateUploadPath(t *testing.T) {
	directory := t.TempDir()
	pngPath := filepath.Join(directory, "asset.png")
	if err := os.WriteFile(pngPath, append(append([]byte{}, validPNGHead...), []byte("payload")...), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("asset.png", pngPath); err != nil {
		t.Fatalf("valid png error = %v", err)
	}

	txtPath := filepath.Join(directory, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("plain text"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("notes.txt", txtPath); err != nil {
		t.Fatalf("valid txt error = %v", err)
	}

	spoofed := filepath.Join(directory, "spoofed.png")
	if err := os.WriteFile(spoofed, []byte("plain text"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("spoofed.png", spoofed); !errors.Is(err, errUploadTypeMismatch) {
		t.Fatalf("spoofed png error = %v, want errUploadTypeMismatch", err)
	}

	zipPath := writeZipFixture(t, []zipFixtureEntry{{Name: "../evil.txt", Data: []byte("x")}})
	if err := validateUploadPath("bundle.zip", zipPath); !errors.Is(err, errUploadArchiveRejected) {
		t.Fatalf("traversal zip error = %v, want errUploadArchiveRejected", err)
	}
	// The ZIP structure check applies to every ZIP-family extension.
	for _, fileName := range []string{"app.apk", "app.ipa", "pkg-1.0.whl", "book.epub"} {
		if err := validateUploadPath(fileName, zipPath); !errors.Is(err, errUploadArchiveRejected) {
			t.Fatalf("traversal archive %s error = %v, want errUploadArchiveRejected", fileName, err)
		}
	}
	safeZip := writeZipFixture(t, []zipFixtureEntry{{Name: "readme.txt", Data: []byte("ok")}})
	if err := validateUploadPath("app.apk", safeZip); err != nil {
		t.Fatalf("valid apk error = %v", err)
	}

	exePath := filepath.Join(directory, "setup.exe")
	if err := os.WriteFile(exePath, []byte("MZ\x90\x00payload"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("setup.exe", exePath); err != nil {
		t.Fatalf("valid exe error = %v", err)
	}
	spoofedMSI := filepath.Join(directory, "setup.msi")
	if err := os.WriteFile(spoofedMSI, []byte("MZ\x90\x00"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("setup.msi", spoofedMSI); !errors.Is(err, errUploadTypeMismatch) {
		t.Fatalf("spoofed msi error = %v, want errUploadTypeMismatch", err)
	}

	tarPath := filepath.Join(directory, "bundle.tar")
	tarContent := make([]byte, 1024)
	copy(tarContent[257:], []byte("ustar\x0000"))
	if err := os.WriteFile(tarPath, tarContent, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("bundle.tar", tarPath); err != nil {
		t.Fatalf("valid tar error = %v", err)
	}

	htmlPath := filepath.Join(directory, "page.html")
	if err := os.WriteFile(htmlPath, []byte("<!doctype html>"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := validateUploadPath("page.html", htmlPath); !errors.Is(err, errUploadTypeMismatch) {
		t.Fatalf("html error = %v, want errUploadTypeMismatch", err)
	}
	var htmlMismatch *uploadTypeMismatchError
	if !errors.As(validateUploadPath("page.html", htmlPath), &htmlMismatch) || htmlMismatch.Reason != "unsupported_asset_extension" {
		t.Fatalf("html reason = %v, want unsupported_asset_extension", htmlMismatch)
	}

	if err := validateUploadPath("missing.png", filepath.Join(directory, "missing.png")); err == nil {
		t.Fatal("validateUploadPath() accepted a missing file")
	} else if errors.Is(err, errUploadTypeMismatch) || errors.Is(err, errUploadArchiveRejected) {
		t.Fatalf("missing file error should be internal, got %v", err)
	}
}

type zipFixtureEntry struct {
	Name string
	Data []byte
	Mode os.FileMode
}

func writeZipFixture(t *testing.T, entries []zipFixtureEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.Name, Method: zip.Deflate}
		if entry.Mode != 0 {
			header.SetMode(entry.Mode)
		}
		part, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("create zip header %q: %v", entry.Name, err)
		}
		if _, err := part.Write(entry.Data); err != nil {
			t.Fatalf("write zip entry %q: %v", entry.Name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func validateZipReaderFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return validateZipReader(bytes.NewReader(data), int64(len(data)))
}

func syntheticZipEntry(name string, compressed, uncompressed uint64) *zip.File {
	return &zip.File{FileHeader: zip.FileHeader{
		Name:               name,
		Method:             zip.Deflate,
		CompressedSize64:   compressed,
		UncompressedSize64: uncompressed,
	}}
}
