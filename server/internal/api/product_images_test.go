package api

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInspectProductImage(t *testing.T) {
	canvas := image.NewRGBA(image.Rect(0, 0, 2, 2))
	canvas.Set(0, 0, color.RGBA{R: 30, G: 80, B: 120, A: 255})

	var pngData bytes.Buffer
	if err := png.Encode(&pngData, canvas); err != nil {
		t.Fatal(err)
	}
	var jpegData bytes.Buffer
	if err := jpeg.Encode(&jpegData, canvas, nil); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		data      []byte
		wantMIME  string
		wantExt   string
		wantError bool
	}{
		{name: "png", data: pngData.Bytes(), wantMIME: "image/png", wantExt: ".png"},
		{name: "jpeg", data: jpegData.Bytes(), wantMIME: "image/jpeg", wantExt: ".jpg"},
		{name: "other content", data: []byte("not an image"), wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mimeType, extension, err := inspectProductImage(test.data)
			if (err != nil) != test.wantError {
				t.Fatalf("inspectProductImage error = %v, want error %v", err, test.wantError)
			}
			if err == nil && (mimeType != test.wantMIME || extension != test.wantExt) {
				t.Fatalf("got (%q, %q), want (%q, %q)", mimeType, extension, test.wantMIME, test.wantExt)
			}
		})
	}
}

func TestValidateProductImageOrder(t *testing.T) {
	current := []string{"img-a", "img-b", "img-c"}
	tests := []struct {
		name      string
		current   []string
		requested []string
		wantError bool
	}{
		{name: "unchanged order", current: current, requested: []string{"img-a", "img-b", "img-c"}},
		{name: "reversed order", current: current, requested: []string{"img-c", "img-b", "img-a"}},
		{name: "rotated order", current: current, requested: []string{"img-b", "img-c", "img-a"}},
		{name: "missing image", current: current, requested: []string{"img-a", "img-b"}, wantError: true},
		{name: "extra image", current: current, requested: []string{"img-a", "img-b", "img-c", "img-d"}, wantError: true},
		{name: "duplicate instead of permutation", current: current, requested: []string{"img-a", "img-a", "img-c"}, wantError: true},
		{name: "image from another product or tenant", current: current, requested: []string{"img-a", "img-b", "img-foreign"}, wantError: true},
		{name: "empty product stays empty", current: nil, requested: []string{}},
		{name: "empty product cannot gain images", current: nil, requested: []string{"img-a"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateProductImageOrder(test.current, test.requested)
			if (err != nil) != test.wantError {
				t.Fatalf("validateProductImageOrder(%v, %v) error = %v, want error %v", test.current, test.requested, err, test.wantError)
			}
			if err != nil && !errors.Is(err, errInvalidImageOrder) {
				t.Fatalf("validateProductImageOrder error = %v, want errInvalidImageOrder", err)
			}
		})
	}
}

func TestNormalizeProductImageAltText(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		want      string
		wantError bool
	}{
		{name: "trims surrounding space", raw: "  商品预览图  ", want: "商品预览图"},
		{name: "blank becomes empty", raw: "   ", want: ""},
		{name: "keeps inner spacing", raw: "订单 与 下载页面", want: "订单 与 下载页面"},
		{name: "240 ascii characters", raw: strings.Repeat("a", 240), want: strings.Repeat("a", 240)},
		{name: "241 ascii characters", raw: strings.Repeat("a", 241), wantError: true},
		{name: "240 chinese characters", raw: strings.Repeat("图", 240), want: strings.Repeat("图", 240)},
		{name: "241 chinese characters", raw: strings.Repeat("图", 241), wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeProductImageAltText(test.raw)
			if (err != nil) != test.wantError {
				t.Fatalf("normalizeProductImageAltText(%q) error = %v, want error %v", test.raw, err, test.wantError)
			}
			if err != nil {
				if !errors.Is(err, errInvalidImageAlt) {
					t.Fatalf("normalizeProductImageAltText error = %v, want errInvalidImageAlt", err)
				}
				return
			}
			if got != test.want {
				t.Fatalf("normalizeProductImageAltText(%q) = %q, want %q", test.raw, got, test.want)
			}
		})
	}
}

// The reorder handler reads image_ids through decodeJSON, which rejects unknown
// fields. These cases pin the parameter layer without touching a database.
func TestReorderProductImagePayloadDecoding(t *testing.T) {
	type payload struct {
		ImageIDs []string `json:"image_ids"`
	}
	tests := []struct {
		name      string
		body      string
		want      []string
		wantError bool
	}{
		{name: "ordered ids", body: `{"image_ids":["img-b","img-a"]}`, want: []string{"img-b", "img-a"}},
		{name: "empty list", body: `{"image_ids":[]}`, want: []string{}},
		{name: "missing field", body: `{}`, want: nil},
		{name: "unknown field", body: `{"image_ids":["img-a"],"tenant_id":"tenant-other"}`, wantError: true},
		{name: "wrong type", body: `{"image_ids":"img-a"}`, wantError: true},
		{name: "trailing value", body: `{"image_ids":["img-a"]}{"image_ids":["img-b"]}`, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("PUT", "/api/v1/cp/products/p1/images/order", strings.NewReader(test.body))
			var decoded payload
			err := decodeJSON(httptest.NewRecorder(), request, &decoded)
			if (err != nil) != test.wantError {
				t.Fatalf("decodeJSON(%s) error = %v, want error %v", test.body, err, test.wantError)
			}
			if err != nil {
				return
			}
			if strings.Join(decoded.ImageIDs, ",") != strings.Join(test.want, ",") || (test.want == nil) != (decoded.ImageIDs == nil) {
				t.Fatalf("decodeJSON(%s) image_ids = %v, want %v", test.body, decoded.ImageIDs, test.want)
			}
		})
	}
}

func TestUpdateProductImageAltPayloadRequiresField(t *testing.T) {
	type payload struct {
		AltText *string `json:"alt_text"`
	}
	request := httptest.NewRequest("PATCH", "/api/v1/cp/products/p1/images/i1", strings.NewReader(`{}`))
	var decoded payload
	if err := decodeJSON(httptest.NewRecorder(), request, &decoded); err != nil {
		t.Fatalf("decodeJSON({}) error = %v", err)
	}
	if decoded.AltText != nil {
		t.Fatalf("alt_text = %v, want nil so the handler answers invalid_image_alt", *decoded.AltText)
	}
	request = httptest.NewRequest("PATCH", "/api/v1/cp/products/p1/images/i1", strings.NewReader(`{"alt_text":" 新说明 "}`))
	if err := decodeJSON(httptest.NewRecorder(), request, &decoded); err != nil {
		t.Fatalf("decodeJSON(alt_text) error = %v", err)
	}
	if decoded.AltText == nil {
		t.Fatal("alt_text = nil, want the submitted value")
	}
	if normalized, err := normalizeProductImageAltText(*decoded.AltText); err != nil || normalized != "新说明" {
		t.Fatalf("normalizeProductImageAltText = (%q, %v), want (新说明, nil)", normalized, err)
	}
}
