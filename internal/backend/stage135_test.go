package backend

import (
	"strings"
	"testing"
)

// Stage 135: MySQL never reads a prefix index (wp_blogs KEY domain (domain(50), path(5))) for ORDER BY; it sorts the
// rows in the order it read them, so ties stay in primary key order. WP_Site_Query orders sites by domain; the expected
// results below were taken on MySQL 8.0.
func TestOrderByPrefixIndexColumn(t *testing.T) {
	s := start(t, t.TempDir())
	defer s.stop(t)
	for _, q := range wpSchema() {
		s.mustQuery(t, q)
	}
	s.mustQuery(t, "INSERT INTO wp_blogs (site_id, domain, path) VALUES (1, 'example.org', '/'), (2, 'wordpress.org', '/'), "+
		"(2, 'wordpress.org', '/foo/'), (2, 'wordpress.org', '/foo/bar/'), (3, 'make.wordpress.org', '/'), (3, 'make.wordpress.org', '/foo/'), "+
		"(1, 'www.w.org', '/'), (1, 'www.w.org', '/foo/'), (1, 'www.w.org', '/foo/bar/'), (1, 'www.w.org', '/make/')")
	for q, want := range map[string]string{
		"SELECT blog_id FROM wp_blogs WHERE (domain LIKE '%make%' OR path LIKE '%make%') ORDER BY domain DESC LIMIT 100": "[10]\n[5]\n[6]\n",
		"SELECT blog_id FROM wp_blogs WHERE (domain LIKE '%make%' OR path LIKE '%make%') ORDER BY domain ASC LIMIT 100":  "[5]\n[6]\n[10]\n",
		"SELECT blog_id FROM wp_blogs ORDER BY domain DESC LIMIT 100":                                                    "[7]\n[8]\n[9]\n[10]\n[2]\n[3]\n[4]\n[5]\n[6]\n[1]\n",
		"SELECT blog_id FROM wp_blogs ORDER BY domain, path LIMIT 3":                                                     "[1]\n[5]\n[6]\n",
		// An index lookup on the prefix index (MySQL: range, Using filesort).
		"SELECT blog_id FROM wp_blogs WHERE domain IN ('make.wordpress.org', 'wordpress.org') ORDER BY domain DESC LIMIT 100": "[2]\n[3]\n[4]\n[5]\n[6]\n",
		"SELECT blog_id FROM wp_blogs WHERE domain LIKE 'www%' ORDER BY domain DESC LIMIT 100":                                "[7]\n[8]\n[9]\n[10]\n",
	} {
		if got := rowsString(t, s, q); got != want {
			t.Errorf("%s\n got: %q\nwant: %q", q, got, want)
		}
	}
	if plan := rowsString(t, s, "EXPLAIN PLAN SELECT blog_id FROM wp_blogs WHERE domain IN ('make.wordpress.org', 'wordpress.org') ORDER BY domain DESC LIMIT 100"); strings.Contains(plan, "reverse: true") || !strings.Contains(plan, "TopN") {
		t.Errorf("an index lookup on a prefix index replaced the sort:\n%s", plan)
	}
	if plan := rowsString(t, s, "EXPLAIN PLAN SELECT blog_id FROM wp_blogs ORDER BY domain DESC LIMIT 100"); !strings.Contains(plan, "TopN") && !strings.Contains(plan, "Sort") {
		t.Errorf("ORDER BY a prefix-indexed column is not sorted:\n%s", plan)
	}
	// A column indexed in full is still read through the index (wp_posts KEY type_status_date).
	if plan := rowsString(t, s, "EXPLAIN PLAN SELECT ID FROM wp_posts ORDER BY post_type, post_status LIMIT 5"); strings.Contains(plan, "TopN") || strings.Contains(plan, "Sort") {
		t.Errorf("ORDER BY a fully indexed column is sorted:\n%s", plan)
	}
}

// Only the sorted key parts count: KEY ab (a, b(5)) gives ORDER BY a its order but not ORDER BY a, b; with both
// KEY cp (c(5)) and KEY cf (c), ORDER BY c reads cf (backwards for DESC, so ties are reversed). Expected values from
// MySQL 8.0.
func TestOrderByPrefixKeyParts(t *testing.T) {
	s := start(t, t.TempDir())
	defer s.stop(t)
	s.mustQuery(t, "CREATE TABLE t2 (id int PRIMARY KEY, a int, b varchar(20), c varchar(20), KEY ab (a, b(5)), KEY cp (c(5)), KEY cf (c))")
	s.mustQuery(t, "INSERT INTO t2 VALUES (1, 2, 'zz', 'b'), (2, 1, 'yy', 'a'), (3, 2, 'aa', 'b'), (4, 1, 'xx', 'a')")
	for _, c := range []struct{ q, want, plan string }{
		{"SELECT id FROM t2 ORDER BY a LIMIT 10", "[4]\n[2]\n[3]\n[1]\n", "t2.a,t2.b"},
		{"SELECT id FROM t2 ORDER BY a, b LIMIT 10", "[4]\n[2]\n[3]\n[1]\n", "TopN"},
		{"SELECT id FROM t2 ORDER BY c DESC LIMIT 10", "[3]\n[1]\n[4]\n[2]\n", "index: [t2.c]"},
	} {
		if got := rowsString(t, s, c.q); got != c.want {
			t.Errorf("%s\n got: %q\nwant: %q", c.q, got, c.want)
		}
		if plan := rowsString(t, s, "EXPLAIN PLAN "+c.q); !strings.Contains(plan, c.plan) {
			t.Errorf("%s: no %s in\n%s", c.q, c.plan, plan)
		}
	}
}
