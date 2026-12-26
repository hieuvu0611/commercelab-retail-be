package main

import (
	"context"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/search"
)

const (
	adminPathPrefix   = "/api/v1/admin/"
	searchReindexPath = "/api/v1/admin/search/reindex"

	searchSyncInterval = 5 * time.Minute
)

type searchEngineError struct{ err error }

func (e searchEngineError) Error() string { return e.err.Error() }

func (e searchEngineError) Unwrap() error { return e.err }

func rebuildSearchIndex(ctx context.Context, store domain.StorefrontStore, prices domain.PriceLookup, client *search.Client) (int, error) {
	refs, err := store.FindPublished(ctx, "", nil)
	if err != nil {
		return 0, err
	}
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.ID
	}
	if err := client.EnsureIndex(ctx); err != nil {
		return 0, searchEngineError{err}
	}
	indexed := 0
	for batch := range slices.Chunk(ids, domain.CatalogueBatchSize) {
		docs, err := searchDocs(ctx, store, prices, batch)
		if err != nil {
			return indexed, err
		}
		added, err := client.BulkIndex(ctx, docs)
		if err != nil {
			return indexed, searchEngineError{err}
		}
		indexed += added
	}
	if err := client.DeleteAllExcept(ctx, ids); err != nil {
		return indexed, searchEngineError{err}
	}
	return indexed, nil
}

type indexSync struct {
	rebuild func(context.Context) (int, error)
	pending chan struct{}
}

func newIndexSync() *indexSync {
	return &indexSync{pending: make(chan struct{}, 1)}
}

func (s *indexSync) bind(rebuild func(context.Context) (int, error)) {
	s.rebuild = rebuild
}

func (s *indexSync) requestRebuild() {
	select {
	case s.pending <- struct{}{}:
	default:
	}
}

func (s *indexSync) run(ctx context.Context, interval time.Duration) {
	if s.rebuild == nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := s.rebuild(ctx); err != nil {
			log.Printf("[catalog] search index rebuild failed, retrying in %s: %v", interval, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.pending:
		case <-ticker.C:
		}
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (s *indexSync) watch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if reads || !strings.HasPrefix(r.URL.Path, adminPathPrefix) || r.URL.Path == searchReindexPath {
			next.ServeHTTP(w, r)
			return
		}
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		if recorder.status < http.StatusMultipleChoices {
			s.requestRebuild()
		}
	})
}
