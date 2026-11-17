package postgres

// publishedArtifactLateral joins the published artifact of one run and key
// through the security-barrier view analysis_published_artifacts. $1 must be
// the dataset.
//
// Callers select their publication pointers in a MATERIALIZED CTE first. A
// plain join lets PostgreSQL expand the view over every published artifact of
// that key (on a year of day releases, ~0.5 s to return one row); OFFSET 0
// keeps the lookup correlated to one (dataset, run, key) while the view still
// applies its active-channel and clean-publication checks.
func publishedArtifactLateral(run, key string) string {
	return `JOIN LATERAL (SELECT a.payload,a.content_sha256,a.schema_version FROM analysis_published_artifacts a
 WHERE a.dataset_id=$1 AND a.run_id=` + run + ` AND a.artifact_key=` + key + ` OFFSET 0) a ON true`
}
