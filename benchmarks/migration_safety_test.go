package benchmarks

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

var migrationBaseline = map[string]int{
	"backoffice-support-service":    13,
	"catalog-pricing-service":       6,
	"fulfillment-shipping-service":  13,
	"iam-auth-service":              19,
	"inventory-warehouse-service":   18,
	"ledger-reconciliation-service": 12,
	"notification-service":          6,
	"order-checkout-service":        19,
	"payment-service":               9,
}

var reviewedMigrations = map[string]string{}

const (
	dropsObject     = "drops an object the previous version may still use"
	dropsColumn     = "drops a column the previous version may still use"
	renames         = "renames something the previous version may still use"
	truncates       = "truncates a table"
	blockingIndex   = "builds or drops an index without CONCURRENTLY and blocks writes"
	needsNoTx       = "uses CONCURRENTLY without -- +goose NO TRANSACTION"
	requiredColumn  = "adds a NOT NULL column without DEFAULT, so inserts of the previous version fail"
	tightensColumn  = "sets NOT NULL on an existing column"
	rewritesColumn  = "changes a column type and rewrites the table under an exclusive lock"
	identifier      = `[\w."]+`
	noTransaction   = "-- +goose NO TRANSACTION"
	gooseUpMarker   = "-- +goose Up"
	gooseDownMarker = "-- +goose Down"
)

var (
	ignoredSQL    = regexp.MustCompile(`'(?:[^']|'')*'|--[^\n]*|/\*[\s\S]*?\*/`)
	createdTable  = regexp.MustCompile(`(?i)\bCREATE\s+(?:(?:GLOBAL\s+|LOCAL\s+)?(?:TEMP|TEMPORARY)\s+|UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(` + identifier + `)`)
	droppedTable  = regexp.MustCompile(`(?i)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(` + identifier + `)`)
	droppedOther  = regexp.MustCompile(`(?i)\bDROP\s+(?:SCHEMA|VIEW|MATERIALIZED\s+VIEW|TYPE|SEQUENCE)\b`)
	droppedIndex  = regexp.MustCompile(`(?i)\bDROP\s+INDEX\s+(CONCURRENTLY\b)?`)
	createdIndex  = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+(CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:` + identifier + `\s+)?ON\s+(?:ONLY\s+)?(` + identifier + `)`)
	truncated     = regexp.MustCompile(`(?i)\bTRUNCATE\b`)
	renamedOther  = regexp.MustCompile(`(?i)\bALTER\s+(?:INDEX|VIEW|TYPE|SCHEMA|SEQUENCE)\b[\s\S]*\bRENAME\b`)
	alteredTable  = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(` + identifier + `)\s+([\s\S]+)`)
	renameClause  = regexp.MustCompile(`(?i)^RENAME\b`)
	dropClause    = regexp.MustCompile(`(?i)^DROP\b`)
	dropCheck     = regexp.MustCompile(`(?i)^DROP\s+CONSTRAINT\b`)
	indexedClause = regexp.MustCompile(`(?i)^ADD\s+(?:CONSTRAINT\s+` + identifier + `\s+)?(?:UNIQUE|PRIMARY\s+KEY)\b`)
	otherAdd      = regexp.MustCompile(`(?i)^ADD\s+(?:CONSTRAINT|CHECK|FOREIGN|UNIQUE|PRIMARY|EXCLUDE)\b`)
	addClause     = regexp.MustCompile(`(?i)^ADD\b`)
	notNull       = regexp.MustCompile(`(?i)\bNOT\s+NULL\b`)
	filled        = regexp.MustCompile(`(?i)\b(?:DEFAULT|GENERATED|SERIAL|BIGSERIAL|SMALLSERIAL)\b`)
	setNotNull    = regexp.MustCompile(`(?i)^ALTER\s+(?:COLUMN\s+)?` + identifier + `\s+SET\s+NOT\s+NULL\b`)
	changedType   = regexp.MustCompile(`(?i)^ALTER\s+(?:COLUMN\s+)?` + identifier + `\s+(?:SET\s+DATA\s+)?TYPE\b`)
	usingIndex    = regexp.MustCompile(`(?i)\bUSING\s+INDEX\b`)
)

func tableName(raw string) string {
	name := strings.ToLower(strings.ReplaceAll(raw, `"`, ""))
	return name[strings.LastIndex(name, ".")+1:]
}

func upSection(sql string) string {
	_, up, found := strings.Cut(sql, gooseUpMarker)
	if !found {
		up = sql
	}
	up, _, _ = strings.Cut(up, gooseDownMarker)
	return ignoredSQL.ReplaceAllStringFunc(up, func(match string) string {
		if strings.HasPrefix(match, "'") {
			return "''"
		}
		return " "
	})
}

func clauses(body string) []string {
	var found []string
	depth, start := 0, 0
	for index, char := range body {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				found = append(found, strings.TrimSpace(body[start:index]))
				start = index + 1
			}
		}
	}
	return append(found, strings.TrimSpace(body[start:]))
}

func clauseProblem(clause string) string {
	switch {
	case renameClause.MatchString(clause):
		return renames
	case dropClause.MatchString(clause) && !dropCheck.MatchString(clause):
		return dropsColumn
	case indexedClause.MatchString(clause) && !usingIndex.MatchString(clause):
		return blockingIndex
	case addClause.MatchString(clause) && !otherAdd.MatchString(clause) && notNull.MatchString(clause) && !filled.MatchString(clause):
		return requiredColumn
	case setNotNull.MatchString(clause):
		return tightensColumn
	case changedType.MatchString(clause):
		return rewritesColumn
	}
	return ""
}

func statementProblems(statement string, created map[string]bool, outsideTransaction bool) []string {
	var problems []string
	if match := droppedTable.FindStringSubmatch(statement); match != nil && !created[tableName(match[1])] {
		problems = append(problems, dropsObject)
	}
	if droppedOther.MatchString(statement) {
		problems = append(problems, dropsObject)
	}
	if match := droppedIndex.FindStringSubmatch(statement); match != nil {
		switch {
		case match[1] == "":
			problems = append(problems, blockingIndex)
		case !outsideTransaction:
			problems = append(problems, needsNoTx)
		}
	}
	if match := createdIndex.FindStringSubmatch(statement); match != nil {
		switch {
		case match[1] != "" && !outsideTransaction:
			problems = append(problems, needsNoTx)
		case match[1] == "" && !created[tableName(match[2])]:
			problems = append(problems, blockingIndex)
		}
	}
	if truncated.MatchString(statement) {
		problems = append(problems, truncates)
	}
	if renamedOther.MatchString(statement) {
		problems = append(problems, renames)
	}
	if match := alteredTable.FindStringSubmatch(statement); match != nil && !created[tableName(match[1])] {
		for _, clause := range clauses(match[2]) {
			if problem := clauseProblem(clause); problem != "" {
				problems = append(problems, problem)
			}
		}
	}
	return problems
}

func migrationProblems(sql string) []string {
	up := upSection(sql)
	created := map[string]bool{}
	for _, match := range createdTable.FindAllStringSubmatch(up, -1) {
		created[tableName(match[1])] = true
	}
	var problems []string
	for _, statement := range strings.Split(up, ";") {
		problems = append(problems, statementProblems(statement, created, strings.Contains(sql, noTransaction))...)
	}
	return problems
}

func unsafeNewMigrations(services fs.FS, baseline map[string]int, reviewed map[string]string) ([]string, error) {
	files, err := fs.Glob(services, "*/migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, file := range files {
		service, _, _ := strings.Cut(file, "/")
		prefix, _, _ := strings.Cut(path.Base(file), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return nil, fmt.Errorf("%s has no version prefix: %w", file, err)
		}
		if version <= baseline[service] || reviewed[file] != "" {
			continue
		}
		sql, err := fs.ReadFile(services, file)
		if err != nil {
			return nil, err
		}
		for _, problem := range migrationProblems(string(sql)) {
			findings = append(findings, file+": "+problem)
		}
	}
	return findings, nil
}

func TestNewMigrationsKeepThePreviousVersionWorking(t *testing.T) {
	services := os.DirFS("../services")
	findings, err := unsafeNewMigrations(services, migrationBaseline, reviewedMigrations)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Errorf("%s (split it into expand and contract releases, or record the review in reviewedMigrations)", finding)
	}
	for service, version := range migrationBaseline {
		files, err := fs.Glob(services, fmt.Sprintf("%s/migrations/%05d_*.sql", service, version))
		if err != nil || len(files) != 1 {
			t.Errorf("baseline %s %d does not name one migration: %v %v", service, version, files, err)
		}
	}
	for file := range reviewedMigrations {
		if _, err := fs.Stat(services, file); err != nil {
			t.Errorf("reviewedMigrations names a missing file: %v", err)
		}
	}
}

func TestMigrationProblems(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want []string
	}{
		{"drop table", "DROP TABLE IF EXISTS a.orders;", []string{dropsObject}},
		{"drop column", "ALTER TABLE a.orders DROP COLUMN total;", []string{dropsColumn}},
		{"drop column without keyword", "ALTER TABLE a.orders DROP total;", []string{dropsColumn}},
		{"rename column", "ALTER TABLE a.orders RENAME COLUMN total TO amount;", []string{renames}},
		{"rename index", "ALTER INDEX a.idx RENAME TO idx2;", []string{renames}},
		{"truncate", "TRUNCATE a.orders;", []string{truncates}},
		{"index on existing table", "CREATE INDEX IF NOT EXISTS i ON a.orders (id);", []string{blockingIndex}},
		{"unique constraint", "ALTER TABLE a.orders ADD CONSTRAINT u UNIQUE (id, x);", []string{blockingIndex}},
		{"concurrent index in transaction", "CREATE INDEX CONCURRENTLY i ON a.orders (id);", []string{needsNoTx}},
		{"required column", "ALTER TABLE a.orders ADD COLUMN note TEXT NOT NULL;", []string{requiredColumn}},
		{"second clause required", "ALTER TABLE a.orders ADD COLUMN x INT NOT NULL DEFAULT 0, ADD y INT NOT NULL;", []string{requiredColumn}},
		{"set not null", "ALTER TABLE a.orders ALTER COLUMN note SET NOT NULL;", []string{tightensColumn}},
		{"type change", "ALTER TABLE a.orders ALTER COLUMN note TYPE VARCHAR(3);", []string{rewritesColumn}},
		{"inside do block", "DO $$ BEGIN IF true THEN ALTER TABLE a.orders DROP COLUMN x; END IF; END $$;", []string{dropsColumn}},
		{"additive column", "ALTER TABLE a.orders ADD COLUMN note TEXT, ADD COLUMN n NUMERIC(10,2) NOT NULL DEFAULT 0;", nil},
		{"new table with index", "CREATE TABLE a.t (id INT NOT NULL); CREATE INDEX i ON a.t (id);", nil},
		{"concurrent index", "-- +goose NO TRANSACTION\n-- +goose Up\nCREATE INDEX CONCURRENTLY i ON a.orders (id);", nil},
		{"replaced check", "ALTER TABLE a.orders DROP CONSTRAINT IF EXISTS c; ALTER TABLE a.orders ADD CONSTRAINT c CHECK (s IN ('A'));", nil},
		{"down section", "-- +goose Up\nSELECT 1;\n-- +goose Down\nDROP TABLE a.orders;", nil},
		{"comments and literals", "-- DROP TABLE a;\n/* TRUNCATE b; */\nINSERT INTO a.t VALUES ('DROP TABLE x; --');", nil},
		{"temporary table", "CREATE TEMPORARY TABLE gone ON COMMIT DROP AS SELECT 1; DROP TABLE gone;", nil},
	}
	for _, test := range cases {
		if got := migrationProblems(test.sql); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestOnlyUnreviewedMigrationsAfterTheBaselineAreChecked(t *testing.T) {
	drop := &fstest.MapFile{Data: []byte("-- +goose Up\nDROP TABLE a.t;")}
	services := fstest.MapFS{
		"s/migrations/00001_old.sql":      drop,
		"s/migrations/00002_new.sql":      drop,
		"s/migrations/00003_reviewed.sql": drop,
		"fresh/migrations/00001_new.sql":  drop,
	}
	findings, err := unsafeNewMigrations(services, map[string]int{"s": 1}, map[string]string{"s/migrations/00003_reviewed.sql": "contract"})
	want := []string{"fresh/migrations/00001_new.sql: " + dropsObject, "s/migrations/00002_new.sql: " + dropsObject}
	if err != nil || !slices.Equal(findings, want) {
		t.Fatalf("got %q %v, want %q", findings, err, want)
	}
}
