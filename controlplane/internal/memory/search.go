package memory

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
)

var exactTerm = regexp.MustCompile(`^([a-z]+[-_]?[0-9]+[a-z0-9_-]*|v?[0-9]+(\.[0-9]+)+([-+][a-z0-9._-]+)?|[0-9]+)$`)

func searchTerms(query string) (terms, patterns []string, exactOnly bool) {
	seen := make(map[string]bool)
	exactOnly = true
	for _, term := range strings.Fields(strings.ToLower(query)) {
		if seen[term] {
			continue
		}
		seen[term] = true
		terms = append(terms, term)
		pattern := ""
		switch {
		case strings.ContainsAny(term, `/\`) && len(term) > 1:
			pattern = `(^|[^a-zA-Z0-9_./:\\-])` + regexp.QuoteMeta(term) + `($|[^a-zA-Z0-9_./:\\-])`
		case exactTerm.MatchString(term):
			left := `(^|[^a-zA-Z0-9_-])`
			right := `($|[^a-zA-Z0-9_-])`
			if strings.Contains(term, ".") {
				// Dots and build suffixes extend a version; sentence punctuation does not.
				left, right = `(^|[^a-zA-Z0-9._-])`, `($|[^a-zA-Z0-9_+.-]|\.(?![a-zA-Z0-9]))`
			}
			pattern = left + regexp.QuoteMeta(term) + right
		default:
			exactOnly = false
		}
		patterns = append(patterns, pattern)
	}
	return terms, patterns, exactOnly
}

func searchVisible(filter string) string {
	return `WITH visible AS MATERIALIZED (
 SELECT m.id,m.version,m.updated_at,lower(concat_ws(E'\n',m.summary,m.body,h.name,m.host_id::text)) AS content
 FROM memory_entries m JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id
 WHERE ` + readAccess + filter + ` AND m.deleted_at IS NULL AND ($2='' OR m.kind=$2)
 AND ($3::bigint=0 OR m.host_id=$3 OR EXISTS (
  SELECT 1 FROM memory_entry_hosts mh WHERE mh.entry_id=m.id AND mh.host_id=$3))
), keywords AS MATERIALIZED (
 SELECT v.id,hit.exact_count,row_number() OVER (ORDER BY hit.exact_count DESC,hit.total DESC,v.updated_at DESC,v.id DESC) AS rank
 FROM visible v CROSS JOIN LATERAL (
  SELECT count(*) AS total,count(*) FILTER(WHERE t.pattern<>'') AS exact_count
  FROM unnest($4::text[],$5::text[]) AS t(term,pattern)
  WHERE CASE WHEN t.pattern='' THEN strpos(v.content,t.term)>0 ELSE v.content ~ t.pattern END
 ) AS hit WHERE hit.total>0
)`
}

func (s *Service) search(ctx context.Context, actor idgen.ID, opt ListOptions) (Page, error) {
	terms, patterns, exactOnly := searchTerms(opt.Query)
	if s.embeddingConfig != nil {
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		cfg, err := s.embeddingConfig(attempt)
		if err == nil && cfg.Version != 0 {
			vector, err := s.embed(attempt, cfg, opt.Query)
			if err == nil {
				if page, err := s.rankSearch(attempt, actor, opt, terms, patterns, exactOnly, cfg, vector); err == nil {
					return page, nil
				}
			}
		}
	}
	return s.rankSearch(ctx, actor, opt, terms, patterns, exactOnly, systemsettings.MemoryEmbeddingConfig{}, embedding{})
}

func (s *Service) rankSearch(ctx context.Context, actor idgen.ID, opt ListOptions, terms, patterns []string,
	exactOnly bool, cfg systemsettings.MemoryEmbeddingConfig, vector embedding) (Page, error) {
	args := []any{actor, opt.Kind, opt.HostID, terms, patterns, opt.Limit + 1, opt.Offset}
	var semantic string
	if vector.dim != 0 {
		// The extension namespace is quoted by PostgreSQL. Materialize eligible
		// rows before computing distances so no hidden or stale vector is ranked.
		semantic = `, eligible AS MATERIALIZED (
 SELECT v.id,v.updated_at,i.embedding FROM visible v
 JOIN memory_embedding_indexes i ON i.entry_id=v.id AND i.entry_version=v.version AND i.config_version=$9
 JOIN system_settings cfg ON cfg.key=$8 AND cfg.version=i.config_version AND cfg.value @> '{"enabled":true}'
 WHERE i.dimensions=$11 AND (NOT $12 OR EXISTS(SELECT 1 FROM keywords k WHERE k.id=v.id))
), semantic AS (
 SELECT e.id,row_number() OVER (ORDER BY e.embedding::` + cfg.VectorSchema + `.vector OPERATOR(` + cfg.VectorSchema + `.<=>)
 $10::` + cfg.VectorSchema + `.vector,e.updated_at DESC,e.id DESC) AS rank FROM eligible e
)`
		args = append(args, systemsettings.MemoryEmbeddingKey, cfg.Version, vector.literal, vector.dim, exactOnly)
	} else {
		semantic = `, semantic AS (SELECT NULL::bigint AS id,NULL::bigint AS rank WHERE false)`
	}
	// Reciprocal ranks keep keyword counts and vector distances on comparable
	// scales, while exact structured terms always retain first priority.
	query := searchVisible(opt.hostFilter(&args)) + semantic + `, fused AS (
 SELECT COALESCE(k.id,s.id) AS id,COALESCE(k.exact_count,0) AS exact_count,
   COALESCE(1.0/(20+k.rank),0)+COALESCE(1.0/(20+s.rank),0) AS score,
   CASE WHEN s.rank IS NULL THEN 'keyword' WHEN k.rank IS NULL THEN 'semantic' ELSE 'both' END AS match
 FROM keywords k FULL JOIN semantic s USING (id)
) SELECT ` + entryColumns() + `,f.match FROM fused f JOIN memory_entries m ON m.id=f.id
JOIN users u ON u.id=$1 LEFT JOIN hosts h ON h.id=m.host_id
ORDER BY f.exact_count DESC,f.score DESC,m.updated_at DESC,m.id DESC LIMIT $6 OFFSET $7`
	return s.readPage(ctx, opt, query, func(entry *Entry) []any { return []any{&entry.SearchMatch} }, args...)
}
