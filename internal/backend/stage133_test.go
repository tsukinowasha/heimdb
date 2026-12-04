package backend

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"
)

// Stage 133: on a multisite network (the parent has wp_blogs), a subsite's blog tables (wp_2_posts and others) follow the
// main site's merge and sync rules, each subsite as its own scope.

// subsiteTables are the blog tables of a subsite (merge.Policy's blogTables, after the prefix).
var subsiteTables = []string{"posts", "postmeta", "options", "comments", "commentmeta", "terms", "term_taxonomy", "term_relationships", "termmeta", "links"}

// createSubsite creates the blog tables of the subsite prefix (wp_2_) with WordPress's definitions and seeds them like
// mergeFixture seeds the main site.
func createSubsite(t *testing.T, db *sql.DB, prefix string) {
	t.Helper()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := conn.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(wpSQLMode)
	for _, q := range wpSchema() {
		for _, name := range subsiteTables {
			if strings.HasPrefix(q, "CREATE TABLE wp_"+name+" (") {
				exec(strings.Replace(q, "CREATE TABLE wp_", "CREATE TABLE "+prefix, 1))
			}
		}
	}
	posts := strings.Replace(insertPost, "wp_posts", prefix+"posts", 1)
	for _, q := range []string{
		"INSERT INTO " + prefix + "options (option_name, option_value) VALUES ('db_version', '60717'), ('rewrite_rules', 'a:1:{}'), " +
			"('siteurl', 'http://sub.prod.example'), ('home', 'http://sub.prod.example'), ('blogname', 'Sub')",
		posts + "(2, 1, 'Sub About', 'publish', 'page', 'about', '', '', '', ''), (7, 1, 'Sub Only', 'publish', 'post', 's', '', '', '', '')",
		"INSERT INTO " + prefix + "terms (term_id, name, slug) VALUES (1, 'Uncategorized', 'uncategorized')",
		"INSERT INTO " + prefix + "term_taxonomy (term_taxonomy_id, term_id, taxonomy, description, count) VALUES (1, 1, 'category', '', 1)",
		"INSERT INTO " + prefix + "term_relationships (object_id, term_taxonomy_id) VALUES (7, 1)",
	} {
		exec(q)
	}
}

// multisiteFixture is mergeFixture with the subsite wp_2_ (and the extra subsites) created before the branch.
func multisiteFixture(t *testing.T, extra ...string) (mainDB, staging *sql.DB, dsn string, stop func()) {
	t.Helper()
	m, dsn, stopServer := branchServer(t)
	for _, q := range []string{
		"INSERT INTO wp_options (option_name, option_value) VALUES ('db_version', '60717'), ('rewrite_rules', 'a:1:{}')",
		"INSERT INTO wp_users (ID, user_login, user_registered) VALUES (1, 'admin', '2026-01-01 00:00:00')",
		insertPost + "(2, 1, 'About', 'publish', 'page', 'about v1', '', '', '', ''), (3, 1, 'Contact', 'publish', 'page', 'c', '', '', '', '')",
	} {
		mustExec(t, m, q)
	}
	for _, prefix := range append([]string{"wp_2_"}, extra...) {
		createSubsite(t, m, prefix)
	}
	mustExec(t, m, "CALL heimdb_branch_create('staging')")
	s := openBranch(t, dsn, "staging")
	return m, s, dsn, func() {
		s.Close()
		stopServer()
	}
}

// rowsWith returns the rows of got that contain all of parts.
func rowsWith(got []string, parts ...string) []string {
	var out []string
	for _, r := range got {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(r, p)
		}
		if ok {
			out = append(out, r)
		}
	}
	return out
}

// Subsite options skip environment-specific options and transients, and match rows by option_name: the same option
// added on both sides is a conflict, not a duplicate key error. Only the written subsite's rewrite_rules are emptied.
func TestMultisiteMergeOptions(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	for _, q := range []string{
		"UPDATE wp_2_options SET option_value = 'http://sub.staging.example' WHERE option_name IN ('siteurl', 'home')",
		"INSERT INTO wp_2_options (option_name, option_value) VALUES ('_transient_foo', 'x'), ('_transient_doing_cron', '1')",
		"UPDATE wp_2_options SET option_value = 'Sub staged' WHERE option_name = 'blogname'",
		"INSERT INTO wp_2_options (option_name, option_value) VALUES ('both', 'staging')",
	} {
		mustExec(t, staging, q)
	}
	mustExec(t, mainDB, "INSERT INTO wp_2_options (option_name, option_value) VALUES ('both', 'prod'), ('_transient_doing_cron', '2')")

	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', 'wp_2_options')")
	for _, want := range []string{
		"wp_2_options|option_name=siteurl|update|none|skip||",
		"wp_2_options|option_name=home|update|none|skip||",
		"wp_2_options|option_name=_transient_foo|insert|none|skip||",
		"wp_2_options|option_name=_transient_doing_cron|insert|insert|skip||",
		"wp_2_options|option_name=blogname|update|none|update||option_value|",
		"wp_2_options|option_name=both|insert|insert|conflict||option_value|",
	} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
	_, err := mainDB.Exec("CALL heimdb_branch_merge('staging')")
	if mysqlErrNo(err) != 51004 || !strings.Contains(err.Error(), "wp_2_options option_name=both") {
		t.Fatalf("merge with a conflict: %v", err)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_resolve('staging', 'wp_2_options', 'option_name=both', 'parent')")
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT option_value FROM wp_2_options WHERE option_name = 'siteurl'":                "http://sub.prod.example",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'home'":                   "http://sub.prod.example",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'blogname'":               "Sub staged",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'both'":                   "prod",
		"SELECT option_value FROM wp_2_options WHERE option_name = '_transient_doing_cron'":  "2",
		"SELECT COUNT(*) FROM wp_2_options WHERE option_name = '_transient_foo'":             "0",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'rewrite_rules'":          "",
		"SELECT option_value FROM wp_options WHERE option_name = 'rewrite_rules'":            "a:1:{}",
		"SELECT COUNT(*) FROM wp_2_options WHERE option_name IN ('siteurl', 'home', 'both')": "3",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// Subsite posts skip revisions and auto-drafts, comments are not merged, and comment and term counts are recounted
// in the subsite after the merge.
func TestMultisiteMergePosts(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	subPost := strings.Replace(insertPost, "wp_posts", "wp_2_posts", 1)
	for _, q := range []string{
		subPost + "(NULL, 1, 'Sub New', 'publish', 'post', 'n', '', '', '', '')",
		subPost + "(NULL, 1, 'Sub About', 'inherit', 'revision', 'about', '', '', '', '')",
		subPost + "(NULL, 1, 'Auto Draft', 'auto-draft', 'post', '', '', '', '', '')",
		"INSERT INTO wp_2_comments (comment_post_ID, comment_author, comment_content, comment_approved) VALUES (2, 'a', 'from staging', '1')",
		"UPDATE wp_2_posts SET comment_count = 5 WHERE post_title = 'Sub New'",
		"UPDATE wp_2_term_taxonomy SET count = 99 WHERE term_taxonomy_id = 1",
	} {
		mustExec(t, staging, q)
	}
	newID := one(t, staging, "SELECT ID FROM wp_2_posts WHERE post_title = 'Sub New'")
	mustExec(t, staging, "INSERT INTO wp_2_term_relationships (object_id, term_taxonomy_id) VALUES ("+newID+", 1)")

	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	for _, want := range [][]string{
		{"wp_2_posts|ID=" + newID + "|insert|none|insert|"},
		{"wp_2_posts|", "|insert|none|skip|", "revision"},
		{"wp_2_posts|", "|insert|none|skip|", "auto-draft"},
		{"wp_2_comments|", "|insert|none|skip|", "not merged"},
	} {
		if len(rowsWith(got, want...)) != 1 {
			t.Errorf("no %v in\n%s", want, strings.Join(got, "\n"))
		}
	}
	if r := rowsWith(got, "wp_2_term_taxonomy|"); len(r) != 0 {
		t.Errorf("the count of term_taxonomy is compared: %v", r)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT COUNT(*) FROM wp_2_posts":                                           "3",
		"SELECT comment_count FROM wp_2_posts WHERE ID = " + newID:                  "0",
		"SELECT count FROM wp_2_term_taxonomy WHERE term_taxonomy_id = 1":           "2",
		"SELECT COUNT(*) FROM wp_2_comments":                                        "0",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'rewrite_rules'": "",
		"SELECT option_value FROM wp_options WHERE option_name = 'rewrite_rules'":   "a:1:{}",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// A subsite's dependent rows pair only with its own posts: a post ID in wp_posts does not make a wp_2_postmeta row
// belong to a post on the parent, and the reverse. Posts not created in one site do not affect the other.
func TestMultisiteDependencyScope(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	// wp_posts has ID 3 and wp_2_posts does not; wp_2_posts has ID 7 and wp_posts does not.
	for _, q := range []string{
		"INSERT INTO wp_2_postmeta (post_id, meta_key, meta_value) VALUES (3, 'orphan', 'x'), (2, 'kept', 'y')",
		"INSERT INTO wp_postmeta (post_id, meta_key, meta_value) VALUES (7, 'orphan', 'x'), (3, 'kept', 'y')",
		insertPost + "(NULL, 1, 'Auto Draft', 'auto-draft', 'post', '', '', '', '', '')",
		strings.Replace(insertPost, "wp_posts", "wp_2_posts", 1) + "(NULL, 1, 'Sub New', 'publish', 'post', 'n', '', '', '', '')",
	} {
		mustExec(t, staging, q)
	}
	draft := one(t, staging, "SELECT ID FROM wp_posts WHERE post_title = 'Auto Draft'")
	sub := one(t, staging, "SELECT ID FROM wp_2_posts WHERE post_title = 'Sub New'")
	if draft != sub {
		t.Fatalf("the branch's posts have different IDs (%s, %s); the test needs the same ID in both sites", draft, sub)
	}
	mustExec(t, staging, "INSERT INTO wp_postmeta (post_id, meta_key, meta_value) VALUES ("+draft+", 'draft_meta', 'z')")
	mustExec(t, staging, "INSERT INTO wp_2_postmeta (post_id, meta_key, meta_value) VALUES ("+sub+", 'sub_meta', 'z')")

	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	for _, want := range [][]string{
		{"wp_2_postmeta|", "|insert|none|skip|", "belongs to a post that is not on the parent"},
		{"wp_postmeta|", "|insert|none|skip|", "belongs to a post that is not on the parent"},
		{"wp_postmeta|", "|insert|none|skip|", "belongs to a post that is not merged"},
	} {
		if len(rowsWith(got, want...)) != 1 {
			t.Errorf("no %v in\n%s", want, strings.Join(got, "\n"))
		}
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT GROUP_CONCAT(meta_key ORDER BY meta_key) FROM wp_2_postmeta": "kept,sub_meta",
		"SELECT GROUP_CONCAT(meta_key ORDER BY meta_key) FROM wp_postmeta":   "kept",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// A subsite's db_version differing refuses the merge and the sync (51005) and names the table; the diff summary
// reports it.
func TestMultisiteDBVersion(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = '60718' WHERE option_name = 'db_version'")
	for _, q := range []string{"CALL heimdb_branch_merge('staging')", "CALL heimdb_branch_sync('staging')"} {
		_, err := mainDB.Exec(q)
		if mysqlErrNo(err) != 51005 || !strings.Contains(err.Error(), "db_version differs (wp_2_options: branch 60718, parent 60717") {
			t.Errorf("%s: %v", q, err)
		}
	}
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging')")
	if len(rowsWith(got, "*|db_version differs|", "wp_2_options: branch 60718, parent 60717")) != 1 {
		t.Errorf("summary:\n%s", strings.Join(got, "\n"))
	}
	// With the main site differing too, the message names every differing table.
	mustExec(t, staging, "UPDATE wp_options SET option_value = '60718' WHERE option_name = 'db_version'")
	_, err := mainDB.Exec("CALL heimdb_branch_merge('staging')")
	if want := "db_version differs (wp_options: branch 60718, parent 60717; wp_2_options: branch 60718, parent 60717; run the WordPress"; mysqlErrNo(err) != 51005 || !strings.Contains(err.Error(), want) {
		t.Errorf("both: %v", err)
	}
	// The main site alone keeps the message without the table name.
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = '60717' WHERE option_name = 'db_version'")
	_, err = mainDB.Exec("CALL heimdb_branch_merge('staging')")
	if want := "db_version differs (branch 60718, parent 60717; run the WordPress"; mysqlErrNo(err) != 51005 || !strings.Contains(err.Error(), want) {
		t.Errorf("main only: %v", err)
	}
	mustExec(t, staging, "UPDATE wp_options SET option_value = '60717' WHERE option_name = 'db_version'")
	// A subsite without a db_version row on one side is not checked.
	mustExec(t, staging, "DELETE FROM wp_2_options WHERE option_name = 'db_version'")
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
}

// More than 10 differing subsites are listed up to 10, with the rest counted.
func TestMultisiteDBVersionMany(t *testing.T) {
	var extra []string
	for i := 3; i <= 13; i++ {
		extra = append(extra, "wp_"+strconv.Itoa(i)+"_")
	}
	mainDB, staging, _, stop := multisiteFixture(t, extra...)
	defer stop()
	for _, prefix := range append([]string{"wp_2_"}, extra...) {
		mustExec(t, staging, "UPDATE "+prefix+"options SET option_value = '60718' WHERE option_name = 'db_version'")
	}
	_, err := mainDB.Exec("CALL heimdb_branch_merge('staging')")
	// Sorted by name: wp_10_ .. wp_13_, wp_2_ .. wp_7_ are listed; wp_8_ and wp_9_ are counted.
	if mysqlErrNo(err) != 51005 || !strings.Contains(err.Error(), "wp_7_options: branch 60718, parent 60717 and 2 more; run the WordPress") ||
		strings.Contains(err.Error(), "wp_8_options") {
		t.Errorf("many: %v", err)
	}
}

// A subsite created on the branch (its tables are new on the branch) is copied whole, as before stage 133: the
// parent's options get siteurl, db_version and the rest, and later merges and syncs are not refused.
func TestMultisiteSubsiteCreatedOnBranch(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	createSubsite(t, staging, "wp_3_")
	got := diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	if len(rowsWith(got, "wp_3_options|merged|5|0|0|0|")) != 1 {
		t.Errorf("merge:\n%s", strings.Join(got, "\n"))
	}
	if got := one(t, mainDB, "SELECT GROUP_CONCAT(option_name ORDER BY option_name) FROM wp_3_options"); got != "blogname,db_version,home,rewrite_rules,siteurl" {
		t.Errorf("wp_3_options: %s", got)
	}
	if got := one(t, mainDB, "SELECT option_value FROM wp_3_options WHERE option_name = 'siteurl'"); got != "http://sub.prod.example" {
		t.Errorf("siteurl: %s", got)
	}
	mustExec(t, staging, "UPDATE wp_3_options SET option_value = 'Sub 3' WHERE option_name = 'blogname'")
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if got := one(t, mainDB, "SELECT option_value FROM wp_3_options WHERE option_name = 'blogname'"); got != "Sub 3" {
		t.Errorf("blogname: %s", got)
	}
}

// Two subsites never mix: a wp_3_postmeta row for an ID that wp_2_posts has on the parent but wp_3_posts does not is
// not treated as on the parent, and posts with the same ID in both subsites keep their own decisions.
func TestMultisiteTwoSubsites(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t, "wp_3_")
	defer stop()
	mustExec(t, mainDB, "DELETE FROM wp_3_term_relationships WHERE object_id = 7")
	mustExec(t, mainDB, "DELETE FROM wp_3_posts WHERE ID = 7") // wp_2_posts still has ID 7 on the parent
	for _, q := range []string{
		"INSERT INTO wp_3_postmeta (post_id, meta_key, meta_value) VALUES (7, 'orphan', 'x')",
		strings.Replace(insertPost, "wp_posts", "wp_2_posts", 1) + "(NULL, 1, 'Sub 2 New', 'publish', 'post', 'n', '', '', '', '')",
		strings.Replace(insertPost, "wp_posts", "wp_3_posts", 1) + "(NULL, 1, 'Auto Draft', 'auto-draft', 'post', '', '', '', '', '')",
	} {
		mustExec(t, staging, q)
	}
	id2 := one(t, staging, "SELECT ID FROM wp_2_posts WHERE post_title = 'Sub 2 New'")
	id3 := one(t, staging, "SELECT ID FROM wp_3_posts WHERE post_title = 'Auto Draft'")
	if id2 != id3 {
		t.Fatalf("the branch's posts have different IDs (%s, %s); the test needs the same ID in both subsites", id2, id3)
	}
	mustExec(t, staging, "INSERT INTO wp_2_postmeta (post_id, meta_key, meta_value) VALUES ("+id2+", 'sub2_meta', 'z')")
	mustExec(t, staging, "INSERT INTO wp_3_postmeta (post_id, meta_key, meta_value) VALUES ("+id3+", 'sub3_meta', 'z')")
	got := diffRows(t, mainDB, "CALL heimdb_branch_diff('staging', '*')")
	for _, want := range [][]string{
		{"wp_3_postmeta|", "|insert|none|skip|", "belongs to a post that is not on the parent"},
		{"wp_3_postmeta|", "|insert|none|skip|", "belongs to a post that is not merged"},
		{"wp_2_postmeta|", "|insert|none|insert|"},
	} {
		if len(rowsWith(got, want...)) != 1 {
			t.Errorf("no %v in\n%s", want, strings.Join(got, "\n"))
		}
	}
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT GROUP_CONCAT(meta_key) FROM wp_2_postmeta": "sub2_meta",
		"SELECT COUNT(*) FROM wp_3_postmeta":               "0",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// A merge that writes only main-site tables empties the main site's rewrite_rules and leaves the subsite's.
func TestMultisiteMainOnlyRewriteRules(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, staging, "UPDATE wp_options SET option_value = 'Staged' WHERE option_name = 'blogname'")
	mustExec(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for q, want := range map[string]string{
		"SELECT option_value FROM wp_options WHERE option_name = 'blogname'":        "Staged",
		"SELECT option_value FROM wp_options WHERE option_name = 'rewrite_rules'":   "",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'rewrite_rules'": "a:1:{}",
	} {
		if got := one(t, mainDB, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// Sync leaves out the subsite's comments like the main site's, and does not copy its environment-specific options.
func TestMultisiteSync(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	for _, q := range []string{
		"INSERT INTO wp_2_comments (comment_post_ID, comment_author, comment_content, comment_approved) VALUES (2, 'a', 'from prod', '1')",
		"UPDATE wp_2_options SET option_value = 'http://sub.other.example' WHERE option_name = 'siteurl'",
		"UPDATE wp_2_options SET option_value = 'Sub prod' WHERE option_name = 'blogname'",
		"INSERT INTO wp_2_options (option_name, option_value) VALUES ('_transient_bar', 'x')",
	} {
		mustExec(t, mainDB, q)
	}
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = 'http://sub.staging.example' WHERE option_name = 'siteurl'")
	got := diffRows(t, mainDB, "CALL heimdb_branch_sync('staging')")
	if len(rowsWith(got, notSynced("wp_2_comments"))) != 1 || len(rowsWith(got, "wp_2_options|synced|0|1|0|2|")) != 1 {
		t.Errorf("sync:\n%s", strings.Join(got, "\n"))
	}
	for q, want := range map[string]string{
		"SELECT COUNT(*) FROM wp_2_comments":                                        "0",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'siteurl'":       "http://sub.staging.example",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'blogname'":      "Sub prod",
		"SELECT COUNT(*) FROM wp_2_options WHERE option_name = '_transient_bar'":    "0",
		"SELECT option_value FROM wp_2_options WHERE option_name = 'rewrite_rules'": "",
	} {
		if got := one(t, staging, q); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
}

// An exclusion pattern that matches subsite tables keeps them excluded (they are not WordPress core tables).
func TestMultisiteExcluded(t *testing.T) {
	mainDB, staging, _, stop := multisiteFixture(t)
	defer stop()
	mustExec(t, mainDB, "CALL heimdb_merge_exclude('wp_2_%')")
	mustExec(t, staging, "UPDATE wp_2_posts SET post_title = 'staged' WHERE ID = 2")
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = 'Sub staged' WHERE option_name = 'blogname'")
	// The excluded subsite's db_version does not refuse the merge or the sync.
	mustExec(t, staging, "UPDATE wp_2_options SET option_value = '60718' WHERE option_name = 'db_version'")
	got := diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')")
	for _, want := range []string{"wp_2_posts|excluded|0|1|0|", "wp_2_options|excluded|0|2|0|"} {
		if len(rowsWith(got, want)) != 1 {
			t.Errorf("no %s:\n%s", want, strings.Join(got, "\n"))
		}
	}
	if got := one(t, mainDB, "SELECT post_title FROM wp_2_posts WHERE ID = 2"); got != "Sub About" {
		t.Errorf("wp_2_posts: %s", got)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_sync('staging')")
}

// Without wp_blogs, wp_2_ tables are ordinary tables as before stage 133 (an auto-draft is merged, comments too).
func TestSubsiteTablesWithoutNetwork(t *testing.T) {
	mainDB, staging, stop := mergeFixture(t)
	defer stop()
	mustExec(t, mainDB, "DROP TABLE wp_blogs")
	for _, q := range []string{
		"CREATE TABLE wp_2_posts (ID bigint unsigned NOT NULL AUTO_INCREMENT PRIMARY KEY, post_title text, post_status varchar(20), post_type varchar(20))",
		"CREATE TABLE wp_2_comments (comment_ID bigint unsigned NOT NULL AUTO_INCREMENT PRIMARY KEY, comment_post_ID bigint unsigned)",
	} {
		mustExec(t, mainDB, q)
	}
	mustExec(t, mainDB, "CALL heimdb_branch_delete('staging')")
	mustExec(t, mainDB, "CALL heimdb_branch_create('staging')")
	mustExec(t, staging, "INSERT INTO wp_2_posts (post_title, post_status, post_type) VALUES ('draft', 'auto-draft', 'post')")
	mustExec(t, staging, "INSERT INTO wp_2_comments (comment_post_ID) VALUES (1)")
	got := strings.Join(diffRows(t, mainDB, "CALL heimdb_branch_merge('staging')"), "\n")
	if !strings.Contains(got, "wp_2_posts|merged|1|0|0|0|") || !strings.Contains(got, "wp_2_comments|merged|1|0|0|0|") {
		t.Errorf("merge:\n%s", got)
	}
}
