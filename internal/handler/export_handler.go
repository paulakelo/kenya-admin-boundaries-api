package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/paula-dot/kenya-admin-boundaries-api/internal/domain"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/repository/postgres"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/service"
	"github.com/paula-dot/kenya-admin-boundaries-api/internal/storage"
)

// ExportHandler manages GeoJSON snapshots in Neon Object Storage, metadata rows in Lakebase Postgres,
// and Neon Realtime query sealing via the local @neon/realtime/server signer.
type ExportHandler struct {
	countySvc         *service.CountyService
	exportRepo        *postgres.ExportRepository
	objectStore       *storage.ObjectStore
	realtimeURL       string
	realtimeSignerURL string
	httpClient        *http.Client
}

// NewExportHandler constructs an ExportHandler for Neon Object Storage + Postgres + Realtime endpoints.
func NewExportHandler(
	countySvc *service.CountyService,
	exportRepo *postgres.ExportRepository,
	objectStore *storage.ObjectStore,
	realtimeURL string,
	realtimeSignerURL string,
) *ExportHandler {
	return &ExportHandler{
		countySvc:         countySvc,
		exportRepo:        exportRepo,
		objectStore:       objectStore,
		realtimeURL:       realtimeURL,
		realtimeSignerURL: strings.TrimRight(realtimeSignerURL, "/"),
		httpClient:        &http.Client{Timeout: 5 * time.Second},
	}
}

type createExportRequest struct {
	Scope string `json:"scope"`
}

// CreateExport generates a GeoJSON snapshot, uploads it to Neon Object Storage ("uploads" bucket),
// records the key in Lakebase Postgres (returning txid for Realtime awaitTxId), and returns a presigned URL.
func (h *ExportHandler) CreateExport(c *gin.Context) {
	if h.objectStore == nil || h.exportRepo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "neon object storage or export repository not configured"})
		return
	}

	var req createExportRequest
	if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON payload"})
		return
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "counties"
	}

	ctx := c.Request.Context()
	var payload []byte
	var err error
	var safeScope string

	if scope == "counties" {
		fc, fcErr := h.countySvc.ListCountiesAsFeatureCollection(ctx)
		if fcErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fcErr.Error()})
			return
		}
		payload, err = json.Marshal(fc)
		safeScope = "counties"
	} else {
		slug := strings.TrimPrefix(scope, "county:")
		cnt, cntErr := h.countySvc.GetCountyBySlug(ctx, slug)
		if cntErr != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": cntErr.Error()})
			return
		}
		fc := buildFeatureCollectionFromCounties([]*domain.County{cnt})
		payload, err = json.Marshal(fc)
		safeScope = "county:" + strings.ReplaceAll(slug, "/", "-")
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to serialize GeoJSON"})
		return
	}

	objectKey := fmt.Sprintf("exports/%s-%d.geojson", strings.ReplaceAll(safeScope, ":", "-"), time.Now().UTC().UnixNano())
	const contentType = "application/geo+json"

	if err := h.objectStore.PutObject(ctx, objectKey, contentType, payload); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("object storage upload failed: %v", err)})
		return
	}

	rec, err := h.exportRepo.Create(ctx, safeScope, objectKey, contentType, int64(len(payload)))
	if err != nil {
		_ = h.objectStore.DeleteObject(ctx, objectKey)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	downloadURL, err := h.objectStore.PresignGet(ctx, objectKey, time.Hour)
	if err == nil {
		rec.DownloadURL = downloadURL
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, rec)
}

// ListExports returns recent boundary exports with fresh presigned Neon Object Storage download URLs.
func (h *ExportHandler) ListExports(c *gin.Context) {
	if h.exportRepo == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "export repository not configured"})
		return
	}

	ctx := c.Request.Context()
	exports, err := h.exportRepo.List(ctx, 20)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if h.objectStore != nil {
		for i := range exports {
			if url, signErr := h.objectStore.PresignGet(ctx, exports[i].ObjectKey, time.Hour); signErr == nil {
				exports[i].DownloadURL = url
			}
		}
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"bucket":  h.bucketName(),
		"exports": exports,
	})
}

// PresignExportURL generates a fresh presigned URL for an existing export row by ID.
func (h *ExportHandler) PresignExportURL(c *gin.Context) {
	if h.exportRepo == nil || h.objectStore == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "neon object storage not configured"})
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid export id"})
		return
	}
	ctx := c.Request.Context()
	exports, err := h.exportRepo.List(ctx, 100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	for _, ex := range exports {
		if ex.ID == id {
			url, signErr := h.objectStore.PresignGet(ctx, ex.ObjectKey, time.Hour)
			if signErr != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": signErr.Error()})
				return
			}
			c.Header("Cache-Control", "no-store")
			c.JSON(http.StatusOK, gin.H{"id": id, "object_key": ex.ObjectKey, "download_url": url})
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "export not found"})
}

// DeleteExport deletes an export row from Lakebase Postgres and its object from Neon Object Storage.
func (h *ExportHandler) DeleteExport(c *gin.Context) {
	if h.exportRepo == nil || h.objectStore == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "neon object storage not configured"})
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid export id"})
		return
	}

	ctx := c.Request.Context()
	objectKey, err := h.exportRepo.DeleteByID(ctx, id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}

	if err := h.objectStore.DeleteObject(ctx, objectKey); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"deleted_id": id, "object_key": objectKey})
}

// RealtimeConfig returns the public NEON_REALTIME_URL (never NEON_REALTIME_SECRET) for browser clients.
func (h *ExportHandler) RealtimeConfig(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"enabled":     h.realtimeURL != "" && h.realtimeSignerURL != "",
		"realtimeUrl": h.realtimeURL,
	})
}

// SealExportsQuery delegates query sealing to the local @neon/realtime/server Node process
// so NEON_REALTIME_SECRET remains strictly server-side.
func (h *ExportHandler) SealExportsQuery(c *gin.Context) {
	if h.realtimeSignerURL == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "neon realtime signer not configured"})
		return
	}

	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, h.realtimeSignerURL+"/seal/exports", bytes.NewReader([]byte("{}")))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := h.httpClient.Do(req)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("realtime signer unreachable: %v", err)})
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}

	c.Header("Cache-Control", "no-store")
	c.Data(resp.StatusCode, "application/json", body)
}

func (h *ExportHandler) bucketName() string {
	if h.objectStore == nil {
		return ""
	}
	return h.objectStore.Bucket()
}
