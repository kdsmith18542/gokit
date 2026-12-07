// Package upload provides advanced file upload handling for Go web applications.
//
// Features:
//   - Streaming file uploads with validation
//   - Pluggable storage backends (Local, S3, GCS, Azure Blob)
//   - File size, type, and extension validation
//   - Checksum calculation and verification
//   - Pre-signed URL generation for direct uploads
//   - Resumable/chunked uploads for large files
//   - Progress tracking and hooks
//
// Example:
//
//	// Initialize with local storage
//	localStorage := storage.NewLocal("./uploads")
//	processor := upload.NewProcessor(localStorage, upload.Options{
//	    MaxFileSize:      10 * 1024 * 1024, // 10MB
//	    AllowedMIMETypes: []string{"image/jpeg", "image/png"},
//	    MaxFiles:         5,
//	})
//
//	// Handle upload in HTTP handler
//	func UploadHandler(w http.ResponseWriter, r *http.Request) {
//	    results, err := processor.Process(r, "files")
//	    if err != nil {
//	        http.Error(w, err.Error(), http.StatusBadRequest)
//	        return
//	    }
//
//	    for _, result := range results {
//	        fmt.Printf("Uploaded: %s -> %s\n", result.OriginalName, result.URL)
//	    }
//	}
//
// For resumable uploads, see the ResumableProcessor in the same package.
package upload

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/kdsmith18542/gokit/upload/storage"
)

// OnSuccessHook is a function type for post-processing after a successful upload.
type OnSuccessHook func(ctx context.Context, result Result)

// OnErrorHook is a function type for handling errors during an upload.
type OnErrorHook func(ctx context.Context, result Result, err error)

// Options configures upload validation and processing.
// All fields are optional and will be ignored if set to zero values.
type Options struct {
	MaxFileSize       int64    // Maximum file size in bytes (0 = no limit)
	AllowedMIMETypes  []string // Allowed MIME types (e.g., ["image/jpeg", "image/*"])
	MaxFiles          int      // Maximum number of files per upload (0 = no limit)
	AllowedExtensions []string // Allowed file extensions (e.g., [".jpg", ".png"])
}

// Result represents the result of a file upload.
// Contains metadata about the uploaded file including its location and properties.
type Result struct {
	OriginalName string    // Original filename from the upload
	Size         int64     // File size in bytes
	MIMEType     string    // Detected MIME type
	URL          string    // Public URL to access the file
	Path         string    // Internal storage path
	Checksum     string    // File checksum for integrity verification
	UploadedAt   time.Time // Upload timestamp
}

// Processor handles file uploads with validation and storage.
// It provides a high-level API for processing multipart form uploads with
// comprehensive validation and storage integration.
type Processor struct {
	storage   storage.Storage
	options   Options
	onSuccess []OnSuccessHook
	onError   []OnErrorHook
}

// NewProcessor creates a new upload processor with the specified storage backend and options.
// The processor will validate and store uploaded files according to the provided options.
//
// Example:
//
//	processor := upload.NewProcessor(storage.NewLocal("./uploads"), upload.Options{
//	    MaxFileSize: 5 * 1024 * 1024,
//	    AllowedMIMETypes: []string{"image/jpeg", "image/png"},
//	})
func NewProcessor(storage storage.Storage, options Options) *Processor {
	return &Processor{
		storage:   storage,
		options:   options,
		onSuccess: make([]OnSuccessHook, 0),
		onError:   make([]OnErrorHook, 0),
	}
}

// OnSuccess registers a hook that will be called after a successful upload.
// Multiple hooks can be registered and will be executed in the order they were added.
//
// Example:
//
//	processor.OnSuccess(func(ctx context.Context, result Result) {
//	    // Generate thumbnail
//	    generateThumbnail(ctx, result.Path)
//	})
//
//	processor.OnSuccess(func(ctx context.Context, result Result) {
//	    // Update database
//	    updateFileRecord(ctx, result)
//	})
func (p *Processor) OnSuccess(hook OnSuccessHook) {
	p.onSuccess = append(p.onSuccess, hook)
}

// OnError registers a hook that will be called when an upload fails.
// Multiple hooks can be registered and will be executed in the order they were added.
//
// Example:
//
//	processor.OnError(func(ctx context.Context, result Result, err error) {
//	    // Log the error
//	    log.Printf("Upload failed for %s: %v", result.OriginalName, err)
//	})
//
//	processor.OnError(func(ctx context.Context, result Result, err error) {
//	    // Send notification
//	    sendUploadFailureNotification(ctx, result, err)
//	})
func (p *Processor) OnError(hook OnErrorHook) {
	p.onError = append(p.onError, hook)
}

// Process handles file upload from an HTTP request.
// Parses the multipart form data, validates files according to the processor options,
// and stores them using the configured storage backend.
//
// The fieldName parameter specifies which form field contains the uploaded files.
// Returns a slice of Result structs, one for each successfully uploaded file.
// If any file fails validation or storage, the entire operation fails.
//
// Example:
//
//	results, err := processor.Process(r, "avatar")
//	if err != nil {
//	    // Handle error
//	    return
//	}
//	for _, result := range results {
//	    fmt.Printf("Uploaded: %s\n", result.URL)
//	}
func (p *Processor) Process(r *http.Request, fieldName string) ([]Result, error) {
	return p.ProcessWithContext(r.Context(), r, fieldName)
}

// ProcessWithContext handles file upload with context support.
// This version accepts a context.Context for observability and cancellation support.
func (p *Processor) ProcessWithContext(ctx context.Context, r *http.Request, fieldName string) ([]Result, error) {
	start := time.Now()

	// Parse multipart form
	// #nosec G120 -- request body capped by http.MaxBytesReader in middleware layer
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return nil, fmt.Errorf("failed to parse multipart form: %w", err)
	}

	files := r.MultipartForm.File[fieldName]
	if len(files) == 0 {
		return nil, fmt.Errorf("no files found in field '%s'", fieldName)
	}

	// Check max files limit
	if p.options.MaxFiles > 0 && len(files) > p.options.MaxFiles {
		return nil, fmt.Errorf("too many files: %d (max: %d)", len(files), p.options.MaxFiles)
	}

	// Pre-allocate results slice for better performance
	results := make([]Result, 0, len(files))

	for _, fileHeader := range files {
		// Notify upload start
		if obs := getObserver(); obs != nil {
			obs.OnUploadStart(ctx, fileHeader.Filename, fileHeader.Size)
		}

		result, err := p.processFile(ctx, fileHeader)
		if err != nil {
			// Notify upload error
			if obs := getObserver(); obs != nil {
				obs.OnUploadError(ctx, fileHeader.Filename, err.Error())
			}

			// Execute error hooks
			for _, hook := range p.onError {
				hook(ctx, result, err)
			}
			return nil, err
		}

		// Notify upload success
		if obs := getObserver(); obs != nil {
			obs.OnUploadEnd(ctx, fileHeader.Filename, fileHeader.Size, time.Since(start), true)
		}

		// Execute success hooks
		for _, hook := range p.onSuccess {
			hook(ctx, result)
		}

		results = append(results, result)
	}

	return results, nil
}

// ProcessSingle processes a single file upload.
// Convenience method for cases where only one file is expected.
// Returns the first uploaded file or an error if no files are found.
//
// Example:
//
//	result, err := processor.ProcessSingle(r, "avatar")
//	if err != nil {
//	    // Handle error
//	    return
//	}
//	fmt.Printf("Uploaded: %s\n", result.URL)
func (p *Processor) ProcessSingle(r *http.Request, fieldName string) (*Result, error) {
	return p.ProcessSingleWithContext(r.Context(), r, fieldName)
}

// ProcessSingleWithContext processes a single file upload with context support.
func (p *Processor) ProcessSingleWithContext(ctx context.Context, r *http.Request, fieldName string) (*Result, error) {
	results, err := p.ProcessWithContext(ctx, r, fieldName)
	if err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return nil, fmt.Errorf("no files uploaded")
	}

	return &results[0], nil
}

// processFile processes a single file
func (p *Processor) processFile(ctx context.Context, fileHeader *multipart.FileHeader) (Result, error) {
	// Validate file size
	if p.options.MaxFileSize > 0 && fileHeader.Size > p.options.MaxFileSize {
		return Result{}, fmt.Errorf("file too large: %d bytes (max: %d)", fileHeader.Size, p.options.MaxFileSize)
	}

	// Validate file extension
	if len(p.options.AllowedExtensions) > 0 {
		ext := strings.ToLower(filepath.Ext(fileHeader.Filename))
		if !p.isAllowedExtension(ext) {
			return Result{}, fmt.Errorf("file extension not allowed: %s", ext)
		}
	}

	// Open the uploaded file
	file, err := fileHeader.Open()
	if err != nil {
		return Result{}, fmt.Errorf("failed to open uploaded file: %w", err)
	}
	defer file.Close()

	// Detect the MIME type from the file content. The client-supplied
	// Content-Type header is not trusted for validation.
	detectedMIMEType, err := sniffMIMEType(file)
	if err != nil {
		return Result{}, fmt.Errorf("failed to detect file type: %w", err)
	}
	detectedMIMEType = refineMIMEType(detectedMIMEType, fileHeader.Filename)
	if len(p.options.AllowedMIMETypes) > 0 && !p.isAllowedMIMEType(detectedMIMEType) {
		return Result{}, fmt.Errorf("file type not allowed: %s", detectedMIMEType)
	}

	// Generate unique filename
	filename := p.generateFilename(fileHeader.Filename)

	// Calculate checksum
	checksum, err := p.calculateChecksum(file)
	if err != nil {
		return Result{}, fmt.Errorf("failed to calculate checksum: %w", err)
	}

	// Reset file position for storage
	if _, err := file.Seek(0, 0); err != nil {
		return Result{}, fmt.Errorf("failed to reset file position: %w", err)
	}

	// Store the file
	path, err := p.storage.Store(filename, file)
	if err != nil {
		return Result{}, fmt.Errorf("failed to store file: %w", err)
	}

	// Get the URL
	url := p.storage.GetURL(path)

	return Result{
		OriginalName: fileHeader.Filename,
		Size:         fileHeader.Size,
		MIMEType:     detectedMIMEType,
		URL:          url,
		Path:         path,
		Checksum:     checksum,
		UploadedAt:   time.Now(),
	}, nil
}

// sniffMIMEType detects the MIME type of a file from its first 512 bytes
// and rewinds the file to the start. The returned type has any parameters
// (e.g. "; charset=utf-8") stripped.
func sniffMIMEType(file multipart.File) (string, error) {
	buf := make([]byte, 512)
	n, err := io.ReadFull(file, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", fmt.Errorf("failed to read file content: %w", err)
	}
	detected := http.DetectContentType(buf[:n])
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("failed to reset file position: %w", err)
	}
	if base, _, found := strings.Cut(detected, ";"); found {
		detected = strings.TrimSpace(base)
	}
	return detected, nil
}

// extensionMIMETypes covers common upload formats that content sniffing
// reports only generically (text/plain, application/zip). It is consulted
// before mime.TypeByExtension, whose table varies by platform.
var extensionMIMETypes = map[string]string{
	".csv":  "text/csv",
	".tsv":  "text/tab-separated-values",
	".txt":  "text/plain",
	".md":   "text/markdown",
	".json": "application/json",
	".xml":  "application/xml",
	".svg":  "image/svg+xml",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text",
	".ods":  "application/vnd.oasis.opendocument.spreadsheet",
	".odp":  "application/vnd.oasis.opendocument.presentation",
	".epub": "application/epub+zip",
}

// refineMIMEType narrows a generic sniffed type using the file extension,
// but only when the content is consistent with it: text-like content may
// become a text format (CSV, JSON, SVG, ...), and zip content may become a
// zip-based document format (DOCX, ODT, EPUB, ...). Anything else, including
// application/octet-stream, keeps the sniffed type, so a client cannot turn
// arbitrary bytes into an allowed type by renaming the file.
func refineMIMEType(sniffed, filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		return sniffed
	}
	extType, ok := extensionMIMETypes[ext]
	if !ok {
		if extType = mime.TypeByExtension(ext); extType == "" {
			return sniffed
		}
		if base, _, found := strings.Cut(extType, ";"); found {
			extType = strings.TrimSpace(base)
		}
	}
	switch sniffed {
	case "text/plain", "text/xml":
		if strings.HasPrefix(extType, "text/") || extType == "application/json" ||
			extType == "application/xml" || extType == "image/svg+xml" {
			return extType
		}
	case "application/zip":
		if strings.HasPrefix(extType, "application/vnd.openxmlformats-officedocument.") ||
			strings.HasPrefix(extType, "application/vnd.oasis.opendocument.") ||
			extType == "application/epub+zip" {
			return extType
		}
	}
	return sniffed
}

// isAllowedMIMEType checks if a MIME type is allowed
func (p *Processor) isAllowedMIMEType(mimeType string) bool {
	for _, allowed := range p.options.AllowedMIMETypes {
		if mimeType == allowed {
			return true
		}
		// Handle wildcard MIME types (e.g., "image/*")
		if strings.HasSuffix(allowed, "/*") {
			baseType := strings.TrimSuffix(allowed, "/*")
			if strings.HasPrefix(mimeType, baseType+"/") {
				return true
			}
		}
	}
	return false
}

// isAllowedExtension checks if a file extension is allowed
func (p *Processor) isAllowedExtension(ext string) bool {
	for _, allowed := range p.options.AllowedExtensions {
		if ext == allowed {
			return true
		}
	}
	return false
}

// generateFilename generates a unique filename
func (p *Processor) generateFilename(originalName string) string {
	ext := filepath.Ext(originalName)
	randomBytes := make([]byte, 16)
	if _, err := rand.Read(randomBytes); err != nil {
		// Fallback to timestamp-based filename if random generation fails
		timestamp := time.Now().UnixNano()
		return fmt.Sprintf("%d%s", timestamp, ext)
	}
	randomHex := hex.EncodeToString(randomBytes)
	timestamp := time.Now().Unix()
	return fmt.Sprintf("%d_%s%s", timestamp, randomHex, ext)
}

// calculateChecksum calculates SHA256 checksum of a file
func (p *Processor) calculateChecksum(reader io.Reader) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, reader); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// ValidateFile validates a file without storing it
func (p *Processor) ValidateFile(fileHeader *multipart.FileHeader) error {
	// Check file size
	if p.options.MaxFileSize > 0 && fileHeader.Size > p.options.MaxFileSize {
		return fmt.Errorf("file too large: %d bytes (max: %d)", fileHeader.Size, p.options.MaxFileSize)
	}

	// Check MIME type from file content (the client-supplied header is not trusted)
	if len(p.options.AllowedMIMETypes) > 0 {
		file, err := fileHeader.Open()
		if err != nil {
			return fmt.Errorf("failed to open uploaded file: %w", err)
		}
		defer file.Close()

		detectedMIMEType, err := sniffMIMEType(file)
		if err != nil {
			return fmt.Errorf("failed to detect file type: %w", err)
		}
		detectedMIMEType = refineMIMEType(detectedMIMEType, fileHeader.Filename)
		if !p.isAllowedMIMEType(detectedMIMEType) {
			return fmt.Errorf("file type not allowed: %s", detectedMIMEType)
		}
	}

	// Check file extension
	if len(p.options.AllowedExtensions) > 0 {
		ext := strings.ToLower(filepath.Ext(fileHeader.Filename))
		if !p.isAllowedExtension(ext) {
			return fmt.Errorf("file extension not allowed: %s", ext)
		}
	}

	return nil
}

// GetOptions returns the current processor options
func (p *Processor) GetOptions() Options {
	return p.options
}

// SetOptions updates the processor options
func (p *Processor) SetOptions(options Options) {
	p.options = options
}
