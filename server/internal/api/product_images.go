package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

const maxProductImageBytes = 8 << 20

// maxProductImageAltText bounds the operator-facing image description. The
// limit counts characters, not bytes, so a 240-character Chinese description is
// accepted exactly like a 240-character ASCII one.
const maxProductImageAltText = 240

var (
	errInvalidImageOrder = errors.New("invalid product image order")
	errInvalidImageAlt   = errors.New("invalid product image alt text")
)

// productImageOrderSQL is the single ordering contract for product images: the
// operator-chosen sort_order first, then the historical columns as a stable
// tie-break for rows that share a position.
const productImageOrderSQL = ` ORDER BY sort_order, created_at, id`

// normalizeProductImageAltText trims operator input and enforces the character
// budget shared by the upload form and the inline editor.
func normalizeProductImageAltText(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if utf8.RuneCountInString(trimmed) > maxProductImageAltText {
		return "", errInvalidImageAlt
	}
	return trimmed, nil
}

// validateProductImageOrder reports whether requested is an exact permutation of
// current: same length, no duplicates, no unknown IDs. Both slices must already
// be scoped to one tenant and one product, so an image belonging to another
// tenant or product is simply missing here and is rejected as a bad order.
func validateProductImageOrder(current, requested []string) error {
	if len(current) != len(requested) {
		return errInvalidImageOrder
	}
	remaining := make(map[string]struct{}, len(current))
	for _, id := range current {
		remaining[id] = struct{}{}
	}
	for _, id := range requested {
		if _, ok := remaining[id]; !ok {
			return errInvalidImageOrder
		}
		delete(remaining, id)
	}
	if len(remaining) != 0 {
		return errInvalidImageOrder
	}
	return nil
}

func inspectProductImage(data []byte) (string, string, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") || config.Width < 1 || config.Height < 1 || config.Width > 8192 || config.Height > 8192 || int64(config.Width)*int64(config.Height) > 40_000_000 {
		return "", "", errors.New("unsupported image or dimensions")
	}
	if format == "png" {
		return "image/png", ".png", nil
	}
	return "image/jpeg", ".jpg", nil
}

func (a *App) uploadProductImage(w http.ResponseWriter, r *http.Request) {
	if allowed, retry := a.allowRequest(r, "product-image-upload", 30, time.Minute); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Please wait before uploading more images.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxProductImageBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_upload", "Choose a JPEG or PNG image smaller than 8 MB.")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if len(r.MultipartForm.File["file"]) != 1 {
		writeError(w, http.StatusBadRequest, "image_required", "Upload exactly one image.")
		return
	}
	productID := chi.URLParam(r, "productID")
	var productName string
	if err := a.db.QueryRow(r.Context(), `SELECT name FROM products WHERE id=$1 AND tenant_id=$2 AND status IN ('DRAFT', 'ACTIVE')`, productID, requestTenantID(r)).Scan(&productName); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "product_not_found", "Product was not found.")
		return
	} else if err != nil {
		a.logError(r, "check product for image upload failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "image_required", "Choose an image to upload.")
		return
	}
	defer file.Close()
	if header.Size <= 0 || header.Size > maxProductImageBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "image_too_large", "Images must be smaller than 8 MB.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProductImageBytes+1))
	if err != nil || len(data) > maxProductImageBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "image_too_large", "Images must be smaller than 8 MB.")
		return
	}
	mimeType, extension, err := inspectProductImage(data)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image", "Upload a valid JPEG or PNG image up to 8192 pixels per side.")
		return
	}
	altText := strings.TrimSpace(r.FormValue("alt_text"))
	if altText == "" {
		altText = productName
	}
	if len(altText) > 240 {
		writeError(w, http.StatusBadRequest, "invalid_alt_text", "Image description must be at most 240 characters.")
		return
	}
	id, err := randomID()
	if err != nil {
		a.logError(r, "create product image id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	key, err := tenantObjectKey(requestTenantID(r), "product-images", id+extension)
	if err != nil {
		a.logError(r, "create product image storage key failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	destination := filepath.Join(a.cfg.StorageDir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		a.logError(r, "create product image directory failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".image-*")
	if err != nil {
		a.logError(r, "create product image temporary file failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		a.logError(r, "write product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		a.logError(r, "sync product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	if err := tmp.Close(); err != nil {
		a.logError(r, "close product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		a.logError(r, "finalize product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	item := productImage{ID: id, URL: "/api/v1/products/" + productID + "/images/" + id, AltText: altText, MIMEType: mimeType, SizeBytes: int64(len(data))}
	tx, err := a.db.Begin(r.Context())
	if err == nil {
		_, err = tx.Exec(r.Context(), `INSERT INTO product_images (id, tenant_id, product_id, object_key, alt_text, mime_type, size_bytes, sort_order) VALUES ($1, $2, $3, $4, $5, $6, $7, (SELECT COALESCE(MAX(sort_order) + 1, 0) FROM product_images WHERE product_id=$3 AND tenant_id=$2))`, item.ID, requestTenantID(r), productID, key, item.AltText, item.MIMEType, item.SizeBytes)
	}
	if err == nil {
		var eventID string
		eventID, err = randomID()
		if err == nil {
			_, err = tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'PRODUCT_IMAGE_UPLOADED','product_image',$4,jsonb_build_object('product_id',$5::text,'size_bytes',$6::bigint))`, eventID, requestTenantID(r), operatorActor(r), item.ID, productID, item.SizeBytes)
		}
	}
	if err == nil {
		err = tx.Commit(r.Context())
	} else if tx != nil {
		_ = tx.Rollback(r.Context())
	}
	if err != nil {
		_ = os.Remove(destination)
		a.logError(r, "save product image metadata failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be uploaded.")
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

// queryProductImages returns one product's images in display order. Callers pass
// a tenant that came from the request context, never from the client.
func (a *App) queryProductImages(ctx context.Context, productID, tenantID string) ([]productImage, error) {
	rows, err := a.db.Query(ctx, `SELECT id, alt_text, mime_type, size_bytes, sort_order FROM product_images WHERE product_id=$1 AND tenant_id=$2`+productImageOrderSQL, productID, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]productImage, 0)
	for rows.Next() {
		var item productImage
		if err := rows.Scan(&item.ID, &item.AltText, &item.MIMEType, &item.SizeBytes, &item.SortOrder); err != nil {
			return nil, err
		}
		item.URL = "/api/v1/products/" + productID + "/images/" + item.ID
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (a *App) listProductImages(w http.ResponseWriter, r *http.Request) {
	productID := chi.URLParam(r, "productID")
	var exists bool
	if err := a.db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM products WHERE id=$1 AND tenant_id=$2)`, productID, requestTenantID(r)).Scan(&exists); err != nil {
		a.logError(r, "check product for images failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Images could not be loaded.")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "product_not_found", "Product was not found.")
		return
	}
	items, err := a.queryProductImages(r.Context(), productID, requestTenantID(r))
	if err != nil {
		a.logError(r, "list product images failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Images could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// reorderProductImages stores an operator-chosen display order. The payload must
// be the exact permutation of this product's images: a missing, extra, duplicated
// or foreign image ID is rejected instead of silently renumbered.
func (a *App) reorderProductImages(w http.ResponseWriter, r *http.Request) {
	productID := chi.URLParam(r, "productID")
	var payload struct {
		ImageIDs []string `json:"image_ids"`
	}
	if err := decodeJSON(w, r, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image_order", "Send image_ids as the full ordered list of this product's images.")
		return
	}
	var exists bool
	if err := a.db.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM products WHERE id=$1 AND tenant_id=$2)`, productID, requestTenantID(r)).Scan(&exists); err != nil {
		a.logError(r, "check product for image reorder failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "product_not_found", "Product was not found.")
		return
	}
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin product image reorder failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
		return
	}
	defer tx.Rollback(r.Context())
	rows, err := tx.Query(r.Context(), `SELECT id FROM product_images WHERE product_id=$1 AND tenant_id=$2`+productImageOrderSQL, productID, requestTenantID(r))
	if err != nil {
		a.logError(r, "load product image order failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
		return
	}
	current := make([]string, 0)
	for rows.Next() {
		var imageID string
		if err := rows.Scan(&imageID); err != nil {
			rows.Close()
			a.logError(r, "scan product image id failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
			return
		}
		current = append(current, imageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		a.logError(r, "iterate product image ids failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
		return
	}
	rows.Close()
	if err := validateProductImageOrder(current, payload.ImageIDs); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image_order", "The new order must list every image of this product exactly once.")
		return
	}
	for position, imageID := range payload.ImageIDs {
		if _, err := tx.Exec(r.Context(), `UPDATE product_images SET sort_order=$1 WHERE id=$2 AND product_id=$3 AND tenant_id=$4`, position, imageID, productID, requestTenantID(r)); err != nil {
			a.logError(r, "save product image order failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
			return
		}
	}
	if len(payload.ImageIDs) > 0 {
		orderedIDs, marshalErr := json.Marshal(payload.ImageIDs)
		if marshalErr != nil {
			a.logError(r, "encode product image order audit failed", marshalErr)
			writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
			return
		}
		eventID, err := randomID()
		if err == nil {
			_, err = tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'PRODUCT_IMAGES_REORDERED','product',$4,jsonb_build_object('product_id',$5::text,'image_ids',$6::jsonb))`, eventID, requestTenantID(r), operatorActor(r), productID, productID, string(orderedIDs))
		}
		if err != nil {
			a.logError(r, "audit product image reorder failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit product image reorder failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order could not be saved.")
		return
	}
	items, err := a.queryProductImages(r.Context(), productID, requestTenantID(r))
	if err != nil {
		a.logError(r, "reload product images after reorder failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image order was saved but the list could not be reloaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// updateProductImageAltText edits the description shown on the public detail
// page. The row lookup is scoped by tenant and product, so an image of another
// tenant answers 404 instead of leaking its existence.
func (a *App) updateProductImageAltText(w http.ResponseWriter, r *http.Request) {
	productID, imageID := chi.URLParam(r, "productID"), chi.URLParam(r, "imageID")
	var payload struct {
		AltText *string `json:"alt_text"`
	}
	if err := decodeJSON(w, r, &payload); err != nil || payload.AltText == nil {
		writeError(w, http.StatusBadRequest, "invalid_image_alt", "Send alt_text for this image.")
		return
	}
	altText, err := normalizeProductImageAltText(*payload.AltText)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_image_alt", "Image description must be at most 240 characters.")
		return
	}
	item := productImage{ID: imageID, AltText: altText}
	err = a.db.QueryRow(r.Context(), `UPDATE product_images SET alt_text=$1 WHERE id=$2 AND product_id=$3 AND tenant_id=$4 RETURNING mime_type, size_bytes`, altText, imageID, productID, requestTenantID(r)).Scan(&item.MIMEType, &item.SizeBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "image_not_found", "Image was not found for this product.")
		return
	}
	if err != nil {
		a.logError(r, "update product image alt text failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image description could not be saved.")
		return
	}
	item.URL = "/api/v1/products/" + productID + "/images/" + item.ID
	writeJSON(w, http.StatusOK, item)
}

func (a *App) deleteProductImage(w http.ResponseWriter, r *http.Request) {
	productID, imageID := chi.URLParam(r, "productID"), chi.URLParam(r, "imageID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin product image delete failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be removed.")
		return
	}
	defer tx.Rollback(r.Context())
	var key string
	err = tx.QueryRow(r.Context(), `DELETE FROM product_images WHERE id=$1 AND product_id=$2 AND tenant_id=$3 RETURNING object_key`, imageID, productID, requestTenantID(r)).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "image_not_found", "Image was not found for this product.")
		return
	}
	if err != nil {
		a.logError(r, "delete product image row failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be removed.")
		return
	}
	eventID, err := randomID()
	if err == nil {
		_, err = tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'PRODUCT_IMAGE_DELETED','product_image',$4,jsonb_build_object('product_id',$5::text))`, eventID, requestTenantID(r), operatorActor(r), imageID, productID)
	}
	if err != nil {
		a.logError(r, "audit product image delete failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be removed.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit product image delete failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be removed.")
		return
	}
	storagePath, validPath := safeStoragePath(a.cfg.StorageDir, key)
	if !validPath {
		a.logger.Error("invalid product image storage path", "image_id", imageID)
	} else if err := os.Remove(storagePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.logger.Error("remove product image file failed", "image_id", imageID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) serveProductImage(w http.ResponseWriter, r *http.Request) {
	var key, mimeType string
	err := a.db.QueryRow(r.Context(), `SELECT pi.object_key, pi.mime_type FROM product_images pi JOIN products p ON p.id=pi.product_id AND p.tenant_id=pi.tenant_id WHERE pi.id=$1 AND pi.product_id=$2 AND pi.tenant_id=$3 AND p.status='ACTIVE'`, chi.URLParam(r, "imageID"), chi.URLParam(r, "productID"), defaultTenantID).Scan(&key, &mimeType)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "image_not_found", "Image was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load public product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be loaded.")
		return
	}
	if _, validPath := safeStoragePath(a.cfg.StorageDir, key); !validPath {
		writeError(w, http.StatusInternalServerError, "image_path_invalid", "The image could not be loaded.")
		return
	}
	a.serveStoredProductImage(w, r, key, mimeType, true)
}

func (a *App) serveSpaceProductImage(w http.ResponseWriter, r *http.Request) {
	var key, mimeType string
	err := a.db.QueryRow(r.Context(), `SELECT pi.object_key, pi.mime_type FROM product_images pi JOIN products p ON p.id=pi.product_id AND p.tenant_id=pi.tenant_id JOIN tenants t ON t.id=p.tenant_id AND t.status='ACTIVE' WHERE t.slug=$1 AND pi.id=$2 AND pi.product_id=$3 AND p.status='ACTIVE'`, chi.URLParam(r, "spaceSlug"), chi.URLParam(r, "imageID"), chi.URLParam(r, "productID")).Scan(&key, &mimeType)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "image_not_found", "Image was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load space product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be loaded.")
		return
	}
	a.serveStoredProductImage(w, r, key, mimeType, true)
}

func (a *App) serveOperatorProductImage(w http.ResponseWriter, r *http.Request) {
	var key, mimeType string
	err := a.db.QueryRow(r.Context(), `SELECT object_key, mime_type FROM product_images WHERE id=$1 AND product_id=$2 AND tenant_id=$3`, chi.URLParam(r, "imageID"), chi.URLParam(r, "productID"), requestTenantID(r)).Scan(&key, &mimeType)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "image_not_found", "Image was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load operator product image failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The image could not be loaded.")
		return
	}
	a.serveStoredProductImage(w, r, key, mimeType, false)
}

func (a *App) serveStoredProductImage(w http.ResponseWriter, r *http.Request, key, mimeType string, public bool) {
	storagePath, validPath := safeStoragePath(a.cfg.StorageDir, key)
	if !validPath {
		writeError(w, http.StatusInternalServerError, "image_path_invalid", "The image could not be loaded.")
		return
	}
	file, err := os.Open(storagePath)
	if err != nil {
		writeError(w, http.StatusNotFound, "image_unavailable", "The image is temporarily unavailable.")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "image_unavailable", "The image is temporarily unavailable.")
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if public {
		w.Header().Set("Cache-Control", "public, max-age=3600")
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	http.ServeContent(w, r, filepath.Base(key), info.ModTime(), file)
}
