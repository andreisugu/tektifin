package jellyfin

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/store"
)

// maxImageUploadBytes caps accepted encoded and decoded image bytes. The request
// read permits one extra byte to detect overflow; base64 input and output use
// separate bounded allocations, not an in-place decode or an image pixel decode.
const maxImageUploadBytes = 4 * 1024 * 1024

// maxImageIndex caps the imageIndex path segment. Jellyfin uses small integers;
// anything above this is a client error, not a valid index.
const maxImageIndex = 999

// --- Path validation helpers ---

// parseImageIndex parses the imageIndex path segment. Returns (index, ok).
func parseImageIndex(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > maxImageIndex {
		return 0, false
	}
	return n, true
}

// validImageTypePath reports whether the imageType path segment maps to a
// canonical Jellyfin image slot.
func validImageTypePath(raw string) bool {
	return store.CanonicalImageType(raw) != ""
}

// --- Indexed item image handlers ---

// writeIndexedImageNotFound matches the official item-image 404 JSON string
// for an existing item, and ProblemDetails when the item itself is absent.
func (h *Handler) writeIndexedImageNotFound(w http.ResponseWriter, itemID, kind string) {
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	writeJSON(w, http.StatusNotFound, fmt.Sprintf("%s does not have an image of type %s", it.Name, kind))
}

// handleGetItemImageByIndex serves GET /Items/{itemId}/Images/{imageType}/{imageIndex}.
// Public read (same auth model as the non-indexed handleItemImage): the route is
// reachable without a session for GET/HEAD, but the item must exist and the
// indexed image must be on disk. ETag/304/Range are preserved via ServeContent.
func (h *Handler) handleGetItemImageByIndex(w http.ResponseWriter, r *http.Request, itemID, imgType, idxRaw string) {
	if h.fetcher == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	itemID = store.NormalizeID(itemID)
	kind := store.CanonicalImageType(imgType)
	if kind == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	idx, ok := parseImageIndex(idxRaw)
	if !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Primary, Logo and Thumb are single-image slots in official 10.10.7;
	// nonzero reads remain missing even when legacy rows exist.
	if kind != "Backdrop" && idx != 0 {
		h.writeIndexedImageNotFound(w, itemID, kind)
		return
	}

	// Index zero can predate the indexed table (scanner and legacy uploads), so
	// retain the legacy path when a file actually exists. When a record does
	// exist, its extension is authoritative for every index.
	rec, err := h.store.GetIndexedImage(itemID, kind, idx)
	if err != nil {
		if idx == 0 && h.fetcher.ImageFilePath(itemID, kind) != "" {
			h.handleItemImage(w, r, itemID, imgType)
			return
		}
		h.writeIndexedImageNotFound(w, itemID, kind)
		return
	}
	filePath := h.fetcher.IndexedImageFilePathForRecord(itemID, kind, idx, rec.ImageTag, rec.FileExt)
	if filePath == "" {
		h.writeIndexedImageNotFound(w, itemID, kind)
		return
	}
	serveImageFile(w, r, filePath, kind)
}

// handleSetItemImageByIndex handles POST /Items/{itemId}/Images/{imageType}/{imageIndex}.
// Admin only. Uploads raw or base64 image bytes (4 MiB cap including decode
// bounds), stores the file at the indexed path, and records the metadata.
func (h *Handler) handleSetItemImageByIndex(w http.ResponseWriter, r *http.Request, itemID, imgType, idxRaw string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	if h.fetcher == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	itemID = store.NormalizeID(itemID)
	kind := store.CanonicalImageType(imgType)
	if kind == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	idx, ok := parseImageIndex(idxRaw)
	if !ok {
		writeWireException(w, wireExceptionArgument)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Official 10.10.7 maps Primary/Logo/Thumb uploads to their single
	// index-0 slot even when the request path carries a nonzero index.
	if kind != "Backdrop" {
		idx = 0
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxImageUploadBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxImageUploadBytes {
		writeWireException(w, wireExceptionArgument)
		return
	}
	data := decodeImageUploadBounded(raw)
	if len(data) < 32 || len(data) > maxImageUploadBytes {
		writeWireException(w, wireExceptionArgument)
		return
	}

	oldRec, lookupErr := h.store.GetIndexedImage(it.ID, kind, idx)
	if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
		writeWireException(w, wireExceptionInternal)
		return
	}
	tag, blurHash, ext, err := h.fetcher.CacheIndexedImageBytes(it.ID, kind, idx, data)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}

	// Index 0 also updates the legacy items-table slot so DTOs and the
	// non-indexed routes stay consistent. CacheIndexedImageBytes never decodes
	// pixels (bounded-memory upload path), so the dimensions are unknown here
	// and the slot's stored dimensions are cleared rather than left stale.
	if idx == 0 {
		applyItemImageTag(it, kind, tag, blurHash, 0, 0)
		if err := h.store.UpsertItem(it); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}

	rec := &store.IndexedImage{
		ItemID:     it.ID,
		ImageType:  kind,
		ImageIndex: idx,
		ImageTag:   tag,
		BlurHash:   blurHash,
		FileExt:    ext,
		SizeBytes:  int64(len(data)),
	}
	if err := h.store.UpsertIndexedImage(rec); err != nil {
		if idx > 0 {
			h.cleanupIndexedImageFile(rec)
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	if idx > 0 && oldRec != nil && (oldRec.ImageTag != tag || oldRec.FileExt != ext) {
		h.cleanupIndexedImageFile(oldRec)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteItemImageByIndex handles DELETE /Items/{itemId}/Images/{imageType}/{imageIndex}.
// Admin only. Removes the indexed file and its store record. Deleting index 0
// also clears the legacy items-table slot and sweeps orphaned higher indexes.
func (h *Handler) handleDeleteItemImageByIndex(w http.ResponseWriter, r *http.Request, itemID, imgType, idxRaw string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	itemID = store.NormalizeID(itemID)
	kind := store.CanonicalImageType(imgType)
	if kind == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	idx, ok := parseImageIndex(idxRaw)
	if !ok {
		writeWireException(w, wireExceptionArgument)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Nonzero deletes on official single-image slots are idempotent no-ops.
	if kind != "Backdrop" && idx != 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	rec, lookupErr := h.store.GetIndexedImage(it.ID, kind, idx)
	if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if idx > 0 {
		// Official Backdrop deletion compacts later indexes in the same store
		// transaction. Content-addressed bytes need no rename; cleanup happens
		// only after the removed row's last reference disappears.
		if err := h.store.DeleteIndexedImageAndShift(it.ID, kind, idx); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		if lookupErr == nil {
			h.cleanupIndexedImageFile(rec)
		} else if h.fetcher != nil {
			h.fetcher.DeleteIndexedImage(it.ID, kind, idx)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if h.fetcher != nil {
		h.fetcher.DeleteIndexedImage(it.ID, kind, idx)
		// DeleteImage makes the index-0 legacy contract explicit for both extensions.
		h.fetcher.DeleteImage(it.ID, kind)
	}
	if err := h.store.DeleteIndexedImage(it.ID, kind, idx); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}

	// Clearing index 0 clears the legacy slot and sweeps higher indexes
	// so no orphaned files or records remain for this type.
	applyItemImageTag(it, kind, "", "", 0, 0)
	if err := h.store.UpsertItem(it); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if h.fetcher != nil {
		h.fetcher.DeleteAllIndexedImages(it.ID, kind)
	}
	_ = h.store.DeleteAllIndexedImages(it.ID, kind)
	w.WriteHeader(http.StatusNoContent)
}

// cleanupIndexedImageFile removes bytes that are no longer referenced by any
// row. Legacy index-based paths are unique to one row; content-addressed paths
// may be shared by duplicate uploads and therefore require a reference count.
func (h *Handler) cleanupIndexedImageFile(rec *store.IndexedImage) {
	if h.fetcher == nil || rec == nil || rec.ImageIndex <= 0 {
		return
	}
	if !metadata.ValidIndexedImageContentTag(rec.ImageTag) {
		h.fetcher.DeleteIndexedImageFile(rec.ItemID, rec.ImageType, rec.ImageIndex, rec.ImageTag, rec.FileExt)
		return
	}
	refs, err := h.store.CountIndexedImageTagRefs(rec.ItemID, rec.ImageType, rec.ImageTag)
	if err == nil && refs == 0 {
		h.fetcher.DeleteIndexedImageFile(rec.ItemID, rec.ImageType, rec.ImageIndex, rec.ImageTag, rec.FileExt)
	}
}

// handleUpdateItemImageIndex handles POST /Items/{itemId}/Images/{imageType}/{imageIndex}/Index?newIndex=N.
// Admin only. Reorders content-addressed rows within the existing sequence.
// Index-zero moves and old index-based rows are rejected rather than risking
// a database/file divergence.
func (h *Handler) handleUpdateItemImageIndex(w http.ResponseWriter, r *http.Request, itemID, imgType, idxRaw string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	itemID = store.NormalizeID(itemID)
	kind := store.CanonicalImageType(imgType)
	if kind == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	// Official 10.10.7 permits index changes only for Backdrop (and
	// Screenshot, which is outside this slice's supported image slots).
	if kind != "Backdrop" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	fromIdx, ok := parseImageIndex(idxRaw)
	if !ok {
		writeWireException(w, wireExceptionArgument)
		return
	}
	newIndexRaw := queryAny(r.URL.Query(), "newIndex", "NewIndex")
	toIdx, ok := parseImageIndex(newIndexRaw)
	if !ok {
		writeWireValidationProblem(w, "newIndex", "The newIndex field is required and must be a non-negative integer.")
		return
	}
	if _, err := h.store.GetItem(itemID, "", false); err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if fromIdx != toIdx {
		if _, err := h.store.GetIndexedImage(itemID, kind, fromIdx); errors.Is(err, sql.ErrNoRows) {
			writeWireException(w, wireExceptionResourceNotFound)
			return
		} else if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		if fromIdx == 0 || toIdx == 0 {
			writeWireValidationProblem(w, "newIndex", "Reordering the legacy index-0 image requires an atomic file and store update.")
			return
		}

		// Only content-addressed rows can move without touching files. Records
		// written by the old index-based layout must be re-uploaded first rather
		// than risking a committed database reorder with stale file names.
		lo, hi := fromIdx, toIdx
		if lo > hi {
			lo, hi = hi, lo
		}
		records, err := h.store.ListIndexedImages(itemID)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		for _, rec := range records {
			if rec.ImageType == kind && rec.ImageIndex >= lo && rec.ImageIndex <= hi && !metadata.ValidIndexedImageContentTag(rec.ImageTag) {
				writeWireValidationProblem(w, "newIndex", "Legacy index-based images must be re-uploaded before reordering.")
				return
			}
		}
	}

	affected, err := h.store.ReorderIndexedImage(itemID, kind, fromIdx, toIdx)
	if errors.Is(err, store.ErrIndexedImageIndexOutOfRange) {
		writeWireValidationProblem(w, "newIndex", "The newIndex must identify an existing image index.")
		return
	}
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if affected == 0 && fromIdx != toIdx {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	// Content-addressed filenames belong to the bytes, not the mutable index.
	// The transaction above is therefore the complete reorder: no file renames.
	w.WriteHeader(http.StatusNoContent)
}

// --- Official /UserImage routes ---

// resolveUserImageTarget determines the target user for /UserImage routes.
// The userId query parameter selects the target; when absent it defaults to
// the caller. Authorization: self or admin.
func (h *Handler) resolveUserImageTarget(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	caller := currentUser(r)
	if caller == nil {
		writeAuthChallenge(w)
		return nil, false
	}
	targetUID := queryAny(r.URL.Query(), "userId", "UserId")
	if targetUID == "" {
		return caller, true
	}
	targetUID = store.NormalizeID(targetUID)
	if targetUID != caller.ID && !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return nil, false
	}
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, "User not found")
		return nil, false
	}
	return target, true
}

// handleGetUserImageOfficial serves GET /UserImage.
// Shares the existing avatar store (user_<id>/Primary) and preserves
// ETag/304/Range via ServeContent.
func (h *Handler) handleGetUserImageOfficial(w http.ResponseWriter, r *http.Request) {
	if h.fetcher == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	target, ok := h.resolveUserImageTarget(w, r)
	if !ok {
		return
	}
	p := h.fetcher.ImageFilePath("user_"+store.NormalizeID(target.ID), "Primary")
	if p == "" {
		writeWireNotFoundProblem(w)
		return
	}
	serveImageFile(w, r, p, "Primary")
}

// handlePostUserImageOfficial handles POST /UserImage.
// Self or admin. Uploads raw or base64 image bytes (4 MiB cap including decode
// bounds) into the existing avatar store and updates the user's avatar tag.
func (h *Handler) handlePostUserImageOfficial(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveUserImageTarget(w, r)
	if !ok {
		return
	}
	if h.fetcher == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxImageUploadBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxImageUploadBytes {
		writeWireException(w, wireExceptionArgument)
		return
	}
	data := decodeImageUploadBounded(raw)
	if len(data) < 32 || len(data) > maxImageUploadBytes {
		writeWireException(w, wireExceptionArgument)
		return
	}
	// User avatars live outside the items table, so the dimensions are discarded.
	tag, _, _, _, err := h.fetcher.CacheImageBytes("user_"+store.NormalizeID(target.ID), "Primary", data)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	_ = h.store.SetUserAvatarTag(target.ID, tag)
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteUserImageOfficial handles DELETE /UserImage.
// Self or admin. Removes the avatar file and clears the user's avatar tag.
func (h *Handler) handleDeleteUserImageOfficial(w http.ResponseWriter, r *http.Request) {
	target, ok := h.resolveUserImageTarget(w, r)
	if !ok {
		return
	}
	if h.fetcher != nil {
		h.fetcher.DeleteImage("user_"+store.NormalizeID(target.ID), "Primary")
	}
	_ = h.store.SetUserAvatarTag(target.ID, "")
	w.WriteHeader(http.StatusNoContent)
}

// --- Shared helpers ---

// serveImageFile opens and serves an image file with ETag, Cache-Control,
// Content-Type, and ServeContent (which handles If-None-Match -> 304, HEAD,
// and Range requests). Same header contract as the existing handleItemImage.
func serveImageFile(w http.ResponseWriter, r *http.Request, filePath, nameHint string) {
	f, err := os.Open(filePath)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	ct := "image/jpeg"
	lower := strings.ToLower(filePath)
	if strings.HasSuffix(lower, ".png") {
		ct = "image/png"
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%x-%x\"", fi.Size(), fi.ModTime().UnixNano()))
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	serveName := nameHint
	if serveName == "" {
		serveName = filepath.Base(filePath)
	}
	http.ServeContent(w, r, serveName, fi.ModTime(), f)
}

// decodeImageUploadBounded accepts raw JPEG/PNG bytes or a base64 payload
// (with optional "base64," data-URL prefix). The encoded input is bounded at
// the read site. Decoding uses a separate bounded output buffer and a bounded
// string conversion; it does not decode image pixels. Returns the raw bytes
// unchanged when they are not valid base64.
func decodeImageUploadBounded(raw []byte) []byte {
	isRaw := (len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF) ||
		(len(raw) >= 4 && raw[0] == 0x89 && raw[1] == 'P' && raw[2] == 'N' && raw[3] == 'G')
	if isRaw {
		return raw
	}
	trimmed := strings.TrimSpace(string(raw))
	if idx := strings.Index(trimmed, "base64,"); idx != -1 {
		trimmed = trimmed[idx+7:]
	}
	// The custom decoder allocates its own output slice; the input string and
	// output slice are separate bounded allocations, not an in-place decode.
	if decoded, err := decodeBase64Bounded(trimmed, maxImageUploadBytes); err == nil && len(decoded) >= 32 {
		return decoded
	}
	return raw
}

// decodeBase64Bounded decodes a base64 string with a hard output cap so a
// malicious payload cannot expand memory beyond the upload budget. The input
// string and decoded slice are separate allocations; neither is an in-place
// or zero-allocation decode.
func decodeBase64Bounded(s string, maxOut int) ([]byte, error) {
	if maxOut < 0 {
		return nil, fmt.Errorf("negative output cap")
	}
	// Reject obviously excessive input before allocating the output slice. The
	// caller's request-body cap provides the normal upper bound on this work.
	if len(s)/4 > maxOut/3+1 {
		return nil, fmt.Errorf("base64 input too large")
	}
	capacity := (len(s) / 4) * 3
	if capacity > maxOut {
		capacity = maxOut
	}
	decoded := make([]byte, 0, capacity)
	appendByte := func(b byte) error {
		if len(decoded) >= maxOut {
			return fmt.Errorf("decoded exceeds cap")
		}
		decoded = append(decoded, b)
		return nil
	}
	for len(s) >= 4 {
		var quad [4]byte
		for i := 0; i < 4; i++ {
			c := s[i]
			switch {
			case c >= 'A' && c <= 'Z':
				quad[i] = c - 'A'
			case c >= 'a' && c <= 'z':
				quad[i] = c - 'a' + 26
			case c >= '0' && c <= '9':
				quad[i] = c - '0' + 52
			case c == '+':
				quad[i] = 62
			case c == '/':
				quad[i] = 63
			case c == '=':
				quad[i] = 0
			default:
				return nil, fmt.Errorf("invalid base64 character")
			}
		}
		b0 := quad[0]<<2 | quad[1]>>4
		b1 := quad[1]<<4 | quad[2]>>2
		b2 := quad[2]<<6 | quad[3]
		if err := appendByte(b0); err != nil {
			return nil, err
		}
		if s[2] != '=' {
			if err := appendByte(b1); err != nil {
				return nil, err
			}
		}
		if s[3] != '=' {
			if err := appendByte(b2); err != nil {
				return nil, err
			}
		}
		s = s[4:]
	}
	if len(s) > 0 {
		return nil, fmt.Errorf("trailing base64 data")
	}
	return decoded, nil
}
