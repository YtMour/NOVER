package api

// Upload validation (v0.8.0).
//
// Delivery files and support attachments are validated before they reach their
// final storage key: the extension whitelist decides which kinds are allowed,
// the magic number must match the claimed kind, and ZIP archives are inspected
// through their central directory only (no entry is ever decompressed) so a
// path-traversal entry or a zip bomb is rejected without expanding it.
//
// The two upload surfaces deliberately keep separate whitelists: attachments
// stay limited to PNG/JPEG/PDF/TXT/ZIP, while a delivery asset is a real
// digital product and also accepts document, archive, installer and script
// formats (see assetKindByExtension).
//
// The errors returned here are deliberately typed: handlers map them to the
// documented API contract (415 upload_type_mismatch, 415 asset_type_unsupported
// or 400 upload_archive_rejected) and the reason strings never carry an
// archive entry name, so a rejected upload cannot be used to probe the storage
// layout.

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	uploadKindPNG  = "png"
	uploadKindJPEG = "jpeg"
	uploadKindPDF  = "pdf"
	uploadKindTXT  = "txt"
	uploadKindZIP  = "zip"

	// uploadHeadLimit is how many leading bytes are inspected for a magic
	// number. Every signature used here is 8 bytes or shorter; TAR needs the
	// bytes at offset 257, so the limit stays comfortably above that.
	uploadHeadLimit = 512

	uploadZipMaxEntries           = 1000
	uploadZipMaxEntryUncompressed = 512 << 20
	uploadZipMaxTotalUncompressed = 1 << 30
	uploadZipMaxEntryRatio        = 200
	uploadZipMaxTotalRatio        = 100
)

// Asset upload families. The family, not the raw extension, decides which
// signature is required and whether the ZIP structure check applies.
const (
	assetKindPNG    = "png"
	assetKindJPEG   = "jpeg"
	assetKindWEBP   = "webp"
	assetKindGIF    = "gif"
	assetKindPDF    = "pdf"
	assetKindText   = "text"   // txt, md, csv, json
	assetKindZip    = "zip"    // zip, apk, ipa, whl, epub
	assetKind7z     = "7z"     // 7z
	assetKindRAR    = "rar"    // rar
	assetKindGZ     = "gz"     // gz
	assetKindTAR    = "tar"    // tar
	assetKindEXE    = "exe"    // exe
	assetKindMSI    = "msi"    // msi
	assetKindBinary = "binary" // dmg, pkg: no reliable signature
	assetKindScript = "script" // ps1, sh, bat, cmd: no signature
)

var errUploadTypeMismatch = errors.New("upload type mismatch")
var errUploadArchiveRejected = errors.New("upload archive rejected")

var uploadKindByExtension = map[string]string{
	".png":  uploadKindPNG,
	".jpg":  uploadKindJPEG,
	".jpeg": uploadKindJPEG,
	".pdf":  uploadKindPDF,
	".txt":  uploadKindTXT,
	".zip":  uploadKindZIP,
}

// uploadMagicByKind lists the accepted leading bytes per kind. ZIP accepts the
// local file header and the empty-archive signature so an empty bundle is still
// a valid upload. TXT is intentionally absent: plain text has no signature.
var uploadMagicByKind = map[string][][]byte{
	uploadKindPNG:  {[]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}},
	uploadKindJPEG: {[]byte{0xff, 0xd8, 0xff}},
	uploadKindPDF:  {[]byte("%PDF-")},
	uploadKindZIP:  {[]byte("PK\x03\x04"), []byte("PK\x05\x06")},
}

// assetKindByExtension is the delivery-asset whitelist. Everything else,
// including HTML/SVG/JS/XHTML, is rejected with asset_type_unsupported: those
// formats would render inside a browser tab instead of downloading as a file.
var assetKindByExtension = map[string]string{
	".png":  assetKindPNG,
	".jpg":  assetKindJPEG,
	".jpeg": assetKindJPEG,
	".webp": assetKindWEBP,
	".gif":  assetKindGIF,

	".pdf":  assetKindPDF,
	".txt":  assetKindText,
	".md":   assetKindText,
	".csv":  assetKindText,
	".json": assetKindText,
	".epub": assetKindZip,

	".zip": assetKindZip,
	".apk": assetKindZip,
	".ipa": assetKindZip,
	".whl": assetKindZip,
	".7z":  assetKind7z,
	".rar": assetKindRAR,
	".gz":  assetKindGZ,
	".tar": assetKindTAR,

	".exe": assetKindEXE,
	".msi": assetKindMSI,
	".dmg": assetKindBinary,
	".pkg": assetKindBinary,

	".ps1": assetKindScript,
	".sh":  assetKindScript,
	".bat": assetKindScript,
	".cmd": assetKindScript,
}

// uploadSignaturePart is one "at Offset the bytes must equal Prefix" check.
type uploadSignaturePart struct {
	Offset int
	Prefix []byte
}

// uploadSignature matches when every part matches (offset checks are ANDed).
type uploadSignature []uploadSignaturePart

var (
	assetPNGSignature      = uploadSignature{{0, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}}}
	assetJPEGSignature     = uploadSignature{{0, []byte{0xff, 0xd8, 0xff}}}
	assetWEBPSignature     = uploadSignature{{0, []byte("RIFF")}, {8, []byte("WEBP")}}
	assetGIFSignature      = uploadSignature{{0, []byte("GIF87a")}}
	assetGIF89Signature    = uploadSignature{{0, []byte("GIF89a")}}
	assetPDFSignature      = uploadSignature{{0, []byte("%PDF-")}}
	assetZIPSignature      = uploadSignature{{0, []byte("PK\x03\x04")}}
	assetEmptyZIPSignature = uploadSignature{{0, []byte("PK\x05\x06")}}
	asset7zSignature       = uploadSignature{{0, []byte{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}}}
	assetRARSignature      = uploadSignature{{0, []byte("Rar!\x1a\x07")}}
	assetGZSignature       = uploadSignature{{0, []byte{0x1f, 0x8b}}}
	assetTARSignature      = uploadSignature{{257, []byte("ustar")}}
	assetEXESignature      = uploadSignature{{0, []byte("MZ")}}
	assetMSISignature      = uploadSignature{{0, []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}}}
)

// assetSignaturesByKind maps a family to the accepted signatures. A family
// that is absent here (text, script, binary) has no reliable signature and is
// accepted on its extension alone.
var assetSignaturesByKind = map[string][]uploadSignature{
	assetKindPNG:  {assetPNGSignature},
	assetKindJPEG: {assetJPEGSignature},
	assetKindWEBP: {assetWEBPSignature},
	assetKindGIF:  {assetGIFSignature, assetGIF89Signature},
	assetKindPDF:  {assetPDFSignature},
	assetKindZip:  {assetZIPSignature, assetEmptyZIPSignature},
	assetKind7z:   {asset7zSignature},
	assetKindRAR:  {assetRARSignature},
	assetKindGZ:   {assetGZSignature},
	assetKindTAR:  {assetTARSignature},
	assetKindEXE:  {assetEXESignature},
	assetKindMSI:  {assetMSISignature},
}

// uploadTypeMismatchError reports a rejected extension or magic number. Reason
// is a stable token: "unsupported_extension", "empty_file" or
// "magic_mismatch".
type uploadTypeMismatchError struct {
	Extension string
	Kind      string
	Reason    string
}

func (e *uploadTypeMismatchError) Error() string {
	return "upload type mismatch (" + e.Reason + ") for extension " + e.Extension
}

func (e *uploadTypeMismatchError) Unwrap() error { return errUploadTypeMismatch }

// uploadArchiveError reports an unsafe ZIP structure. Reason is a short,
// user-safe phrase that never contains an archive entry name.
type uploadArchiveError struct {
	Reason string
}

func (e *uploadArchiveError) Error() string {
	return "upload archive rejected: " + e.Reason
}

func (e *uploadArchiveError) Unwrap() error { return errUploadArchiveRejected }

func uploadExtension(fileName string) string {
	return strings.ToLower(filepath.Ext(strings.TrimSpace(fileName)))
}

// uploadKindForFileName applies the extension whitelist without looking at the
// content, so a caller can reject an unsupported kind before reading the body.
func uploadKindForFileName(fileName string) (string, error) {
	extension := uploadExtension(fileName)
	kind, ok := uploadKindByExtension[extension]
	if !ok {
		return "", &uploadTypeMismatchError{Extension: extension, Reason: "unsupported_extension"}
	}
	return kind, nil
}

// inspectUploadKind returns the validated kind of one upload by checking the
// extension whitelist and then the magic number. TXT skips the magic check.
func inspectUploadKind(fileName string, head []byte) (string, error) {
	kind, err := uploadKindForFileName(fileName)
	if err != nil {
		return "", err
	}
	if kind == uploadKindTXT {
		return kind, nil
	}
	extension := uploadExtension(fileName)
	if len(head) == 0 {
		return "", &uploadTypeMismatchError{Extension: extension, Kind: kind, Reason: "empty_file"}
	}
	for _, magic := range uploadMagicByKind[kind] {
		if bytes.HasPrefix(head, magic) {
			return kind, nil
		}
	}
	return "", &uploadTypeMismatchError{Extension: extension, Kind: kind, Reason: "magic_mismatch"}
}

// assetKindForFileName applies the delivery-asset whitelist without looking at
// the content. An unknown extension is rejected before the body is buffered.
func assetKindForFileName(fileName string) (string, error) {
	extension := uploadExtension(fileName)
	kind, ok := assetKindByExtension[extension]
	if !ok {
		return "", &uploadTypeMismatchError{Extension: extension, Reason: "unsupported_asset_extension"}
	}
	return kind, nil
}

// inspectAssetKind validates one delivery asset: whitelist first, then the
// signature required by its family (text, script and binary families have
// none). ZIP-family extensions still get the structural check separately.
func inspectAssetKind(fileName string, head []byte) (string, error) {
	kind, err := assetKindForFileName(fileName)
	if err != nil {
		return "", err
	}
	signatures, ok := assetSignaturesByKind[kind]
	if !ok {
		return kind, nil
	}
	extension := uploadExtension(fileName)
	if len(head) == 0 {
		return "", &uploadTypeMismatchError{Extension: extension, Kind: kind, Reason: "empty_file"}
	}
	for _, signature := range signatures {
		if signatureMatches(signature, head) {
			return kind, nil
		}
	}
	return "", &uploadTypeMismatchError{Extension: extension, Kind: kind, Reason: "magic_mismatch"}
}

func signatureMatches(signature uploadSignature, head []byte) bool {
	if len(signature) == 0 {
		return false
	}
	for _, part := range signature {
		end := part.Offset + len(part.Prefix)
		if len(head) < end {
			return false
		}
		if !bytes.Equal(head[part.Offset:end], part.Prefix) {
			return false
		}
	}
	return true
}

// assetKindUsesZipCheck reports whether a delivery asset must also pass the ZIP
// central-directory check (zip/apk/ipa/whl/epub).
func assetKindUsesZipCheck(kind string) bool {
	return kind == assetKindZip
}

// uploadHead returns at most uploadHeadLimit leading bytes for inspection.
func uploadHead(data []byte) []byte {
	if len(data) > uploadHeadLimit {
		return data[:uploadHeadLimit]
	}
	return data
}

// readUploadHead reads the leading bytes of an already written temporary file.
func readUploadHead(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buffer := make([]byte, uploadHeadLimit)
	read, err := io.ReadFull(file, buffer)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buffer[:read], nil
}

// validateUploadPath runs the full content check for a delivery asset on a
// written temporary file: whitelist and signature first, then the ZIP
// structure for ZIP-family archives.
func validateUploadPath(fileName, path string) error {
	head, err := readUploadHead(path)
	if err != nil {
		return err
	}
	kind, err := inspectAssetKind(fileName, head)
	if err != nil {
		return err
	}
	if !assetKindUsesZipCheck(kind) {
		return nil
	}
	return validateZipArchive(path)
}

// validateZipArchive inspects one ZIP file through its central directory only.
func validateZipArchive(path string) error {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return &uploadArchiveError{Reason: "it could not be read as a ZIP archive"}
	}
	defer reader.Close()
	return validateZipEntries(reader.File)
}

// validateZipReader is the in-memory variant used for buffered uploads.
func validateZipReader(readerAt io.ReaderAt, size int64) error {
	reader, err := zip.NewReader(readerAt, size)
	if err != nil {
		return &uploadArchiveError{Reason: "it could not be read as a ZIP archive"}
	}
	return validateZipEntries(reader.File)
}

// validateZipEntries enforces entry count, expansion and compression-ratio
// limits plus entry-name safety. Sizes come from the central directory, which
// is what an extractor would honour, and nothing is decompressed here.
func validateZipEntries(entries []*zip.File) error {
	if len(entries) > uploadZipMaxEntries {
		return &uploadArchiveError{Reason: "it has too many entries (max 1000)"}
	}
	var totalCompressed, totalUncompressed uint64
	for _, entry := range entries {
		if err := validateZipEntryName(entry.Name); err != nil {
			return err
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return &uploadArchiveError{Reason: "it contains a symbolic link entry"}
		}
		if entry.UncompressedSize64 > uploadZipMaxEntryUncompressed {
			return &uploadArchiveError{Reason: "an entry expands beyond 512 MiB"}
		}
		if entry.CompressedSize64 == 0 {
			if entry.UncompressedSize64 > 0 {
				return &uploadArchiveError{Reason: "an entry has an unsafe compression ratio (max 200:1)"}
			}
		} else if entry.UncompressedSize64 > entry.CompressedSize64*uploadZipMaxEntryRatio {
			return &uploadArchiveError{Reason: "an entry has an unsafe compression ratio (max 200:1)"}
		}
		totalCompressed += entry.CompressedSize64
		totalUncompressed += entry.UncompressedSize64
	}
	if totalUncompressed > uploadZipMaxTotalUncompressed {
		return &uploadArchiveError{Reason: "the archive expands beyond 1 GiB"}
	}
	if totalCompressed == 0 {
		if totalUncompressed > 0 {
			return &uploadArchiveError{Reason: "the archive has an unsafe overall compression ratio (max 100:1)"}
		}
	} else if totalUncompressed > totalCompressed*uploadZipMaxTotalRatio {
		return &uploadArchiveError{Reason: "the archive has an unsafe overall compression ratio (max 100:1)"}
	}
	return nil
}

func validateZipEntryName(name string) error {
	switch {
	case name == "":
		return &uploadArchiveError{Reason: "it contains an entry with an empty name"}
	case strings.ContainsRune(name, '\\'):
		return &uploadArchiveError{Reason: "it contains a backslash path entry"}
	case strings.HasPrefix(name, "/"):
		return &uploadArchiveError{Reason: "it contains an absolute path entry"}
	case strings.ContainsRune(name, ':'):
		return &uploadArchiveError{Reason: "it contains a drive-qualified path entry"}
	case strings.ContainsRune(name, 0):
		return &uploadArchiveError{Reason: "it contains an invalid entry name"}
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return &uploadArchiveError{Reason: "it contains a parent-directory (..) entry"}
		}
	}
	return nil
}

// writeUploadGuardError maps a guard error to the documented API contract and
// reports whether the error was handled. Non-guard errors are left to the
// caller so it can answer with an internal error.
func writeUploadGuardError(w http.ResponseWriter, err error) bool {
	return writeGuardError(w, err, "unsupported_extension", "upload_type_mismatch",
		"Choose a PNG, JPEG, PDF, TXT, or ZIP file.")
}

// writeAssetUploadGuardError maps a delivery-asset guard error: an unknown
// extension is asset_type_unsupported, a content mismatch stays
// upload_type_mismatch, and an unsafe archive is upload_archive_rejected.
func writeAssetUploadGuardError(w http.ResponseWriter, err error) bool {
	return writeGuardError(w, err, "unsupported_asset_extension", "asset_type_unsupported",
		"Choose a supported delivery file type.")
}

func writeGuardError(w http.ResponseWriter, err error, unsupportedReason, unsupportedCode, unsupportedMessage string) bool {
	var archiveErr *uploadArchiveError
	if errors.As(err, &archiveErr) {
		writeError(w, http.StatusBadRequest, "upload_archive_rejected", "The ZIP archive was rejected: "+archiveErr.Reason+".")
		return true
	}
	var mismatchErr *uploadTypeMismatchError
	if errors.As(err, &mismatchErr) {
		message := "The file content does not match its extension."
		code := "upload_type_mismatch"
		if mismatchErr.Reason == unsupportedReason {
			message = unsupportedMessage
			code = unsupportedCode
		}
		writeError(w, http.StatusUnsupportedMediaType, code, message)
		return true
	}
	return false
}
