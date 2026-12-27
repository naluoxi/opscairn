package api

import (
	"cmp"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

func (s *Server) putAssetOrder(c *gin.Context) {
	manager, ok := s.authz.(*authz.Service)
	kind := c.Param("kind")
	if !ok || kind == "databases" && !s.database.Enabled() {
		preferencesError(c, auth.ErrPreferencesDenied)
		return
	}
	var input struct {
		AccountID idgen.ID `json:"account_id"`
		Before    []string `json:"before"`
		After     []string `json:"after"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		preferencesError(c, auth.ErrPreferencesInvalid)
		return
	}
	if err := manager.PutAssetOrder(c.Request.Context(), actorFrom(c), cookieValue(c, sessionCookie), input.AccountID, kind, input.Before, input.After); err != nil {
		preferencesError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Only Web lists use personal order. Unknown IDs keep their original order at
// the end, including newly granted resources with lower numeric IDs.
func writeOrderedAssets[T any](c *gin.Context, s *Server, kind string, items []T, id func(T) idgen.ID) {
	c.Header("Cache-Control", "private, no-store")
	if manager, ok := s.authz.(*authz.Service); ok && !s.authDisabled && len(items) > 1 {
		ranks, err := manager.AssetRanks(c.Request.Context(), actorFrom(c), kind)
		if err != nil {
			preferencesError(c, err)
			return
		}
		if len(ranks) > 0 {
			rank := func(item T) int { return cmp.Or(ranks[id(item)], math.MaxInt) }
			slices.SortStableFunc(items, func(a, b T) int { return cmp.Compare(rank(a), rank(b)) })
		}
	}
	c.JSON(http.StatusOK, items)
}
