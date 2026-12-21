package core

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// smallPages lowers the panel's page size for one test.
func smallPages(t *testing.T, n int) {
	old := panelPageSize
	panelPageSize = n
	t.Cleanup(func() { panelPageSize = old })
}

// The pager places the page inside the list, keeps the filters in its links and
// drops everything else (a flash would show again).
func TestPagerBoundsAndLinks(t *testing.T) {
	keep := url.Values{"p": {"bolha"}, "f": {"new"}, "x": {""}}
	for _, c := range []struct {
		page, total           int
		want, from, to, pages int
		prev, next            string
	}{
		{1, 0, 1, 0, 0, 1, "", ""},
		{1, 7, 1, 1, 3, 3, "", "/queue?f=new&p=bolha&page=2"},
		{2, 7, 2, 4, 6, 3, "/queue?f=new&p=bolha", "/queue?f=new&p=bolha&page=3"},
		{3, 7, 3, 7, 7, 3, "/queue?f=new&p=bolha&page=2", ""},
		{99, 7, 3, 7, 7, 3, "/queue?f=new&p=bolha&page=2", ""}, // past the end: the last page
		{0, 6, 1, 1, 3, 2, "", "/queue?f=new&p=bolha&page=2"},
	} {
		pg := newPager("/queue", keep, c.page, 3, c.total)
		if pg.Page != c.want || pg.From != c.from || pg.To != c.to || pg.Pages != c.pages || pg.Prev != c.prev || pg.Next != c.next || pg.Total != c.total {
			t.Errorf("page %d of %d items: %+v", c.page, c.total, pg)
		}
		if pg.offset != (pg.Page-1)*3 || pg.pageSize != 3 {
			t.Errorf("page %d: offset %d size %d", c.page, pg.offset, pg.pageSize)
		}
	}
	if pg := newPager("/audit", nil, 2, 3, 7); pg.Prev != "/audit" || pg.Next != "/audit?page=3" {
		t.Errorf("no filters: %+v", pg)
	}
	for q, want := range map[string]int{"": 1, "page=abc": 1, "page=-2": 1, "page=0": 1, "page=4": 4, "page=99999999999": 1_000_000} {
		r, _ := http.NewRequest(http.MethodGet, "/queue?"+q, nil)
		if got := pageParam(r); got != want {
			t.Errorf("%q: page %d, want %d", q, got, want)
		}
	}
}

// The queue is cut across services in reading order; each service keeps its full count.
func TestWindowQueueCrossesServices(t *testing.T) {
	items := func(svc string, n int) []itemView {
		var out []itemView
		for i := range n {
			out = append(out, itemView{Service: svc, ID: fmt.Sprint(i)})
		}
		return out
	}
	ps := []profileView{
		{ID: "a", Services: []serviceView{{ID: "s1", Items: items("s1", 4)}, {ID: "s2", Items: items("s2", 0), Error: "unavailable"}}},
		{ID: "b", Services: []serviceView{{ID: "s3", Items: items("s3", 3)}}},
	}
	if n := queueTotal(ps); n != 7 {
		t.Fatalf("total %d", n)
	}
	if n := windowQueue(ps, 3, 3); n != 7 {
		t.Fatalf("window total %d", n)
	}
	s1, s2, s3 := ps[0].Services[0], ps[0].Services[1], ps[1].Services[0]
	if s1.Total != 4 || len(s1.Items) != 1 || s1.Items[0].ID != "3" || s2.Total != 0 || len(s2.Items) != 0 || s3.Total != 3 || len(s3.Items) != 2 || s3.Items[1].ID != "1" {
		t.Fatalf("window: %+v / %+v / %+v", s1, s2, s3)
	}
	if windowQueue(ps, 100, 3); len(ps[0].Services[0].Items)+len(ps[1].Services[0].Items) != 0 {
		t.Fatal("an offset past the end keeps items")
	}
}

// The panel's queue pages, keeps the profile and filter in the links, and its cards
// and headings count the whole queue.
func TestQueuePages(t *testing.T) {
	w := newWorld(t)
	smallPages(t, 3)
	var ids []string
	for i := range 7 {
		id := uniq()
		ids = append(ids, id)
		w.bolha.add(id, fmt.Sprintf("pager%d", i), fmt.Sprintf("pager%d@example.org", i), "hello, I would like to join")
	}
	b := w.login("p1")
	_, _, page := b.do(http.MethodGet, "/queue?p=bolha&f=new&page=2", nil)
	for _, want := range []string{"Showing 4–6 of 7", "page 2 of 3", `href="/queue?f=new&amp;p=bolha" rel="prev"`, `href="/queue?f=new&amp;p=bolha&amp;page=3" rel="next"`, "bolha.us · 7 pending", "@pager3", "@pager5"} {
		if !strings.Contains(page, want) {
			t.Errorf("page 2: missing %q", want)
		}
	}
	for _, gone := range []string{"@pager2<", "@pager6<", "jornalismo.social · "} {
		if strings.Contains(page, gone) {
			t.Errorf("page 2: shows %q", gone)
		}
	}
	// Page 1 shows every service, the empty one too; past the end is the last page.
	if _, _, page := b.do(http.MethodGet, "/queue", nil); !strings.Contains(page, "Showing 1–3 of 7") || !strings.Contains(page, "jornalismo.social · 0 pending") || !strings.Contains(page, `aria-disabled="true">← Previous`) {
		t.Error("page 1: no pager, or the empty service is missing")
	}
	if _, _, page := b.do(http.MethodGet, "/queue?page=40", nil); !strings.Contains(page, "Showing 7–7 of 7") || !strings.Contains(page, "@pager6<") || !strings.Contains(page, `Next →</span>`) {
		t.Error("page 40: not the last page")
	}
	// A filter that keeps fewer requests has fewer pages; the cards still count them all.
	if _, _, page := b.do(http.MethodGet, "/queue?f=escalated", nil); strings.Contains(page, `class="pager"`) || !strings.Contains(page, `<span class="n">7</span>`) {
		t.Error("escalated: a pager for nothing, or the cards count the page")
	}
}

// The pager's line exists in both languages (a missing key would render its raw id).
func TestPagerInBothLanguages(t *testing.T) {
	tmpl, err := parseTemplates(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"en":    {"Showing 4–6 of 7", "page 2 of 3", "← Previous", "Next →", `aria-label="Pages"`},
		"pt-BR": {"Mostrando 4–6 de 7", "página 2 de 3", "← Anterior", "Próxima →", `aria-label="Páginas"`},
	}
	for lang, texts := range want {
		var b strings.Builder
		v := viewData{T: strs(lang), Pager: newPager("/queue", nil, 2, 3, 7)}
		if err := tmpl.ExecuteTemplate(&b, "pager", v); err != nil {
			t.Fatal(err)
		}
		for _, s := range texts {
			if !strings.Contains(b.String(), s) {
				t.Errorf("%s: missing %q in %s", lang, s, b.String())
			}
		}
	}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, "pager", viewData{T: strs("en"), Pager: newPager("/queue", nil, 1, 3, 3)}); err != nil || strings.TrimSpace(b.String()) != "" {
		t.Errorf("one page has a pager: %v %q", err, b.String())
	}
}

// The API's queue and search take limit and offset, answer them with the total, keep
// the counts over the whole queue, and refuse a page out of range.
func TestAPIQueueAndSearchPaged(t *testing.T) {
	w := newWorld(t)
	for i := range 7 {
		w.bolha.add(uniq(), fmt.Sprintf("apipg%d", i), "same@example.org", "hello, I would like to join")
	}
	tok := w.login("p1").readToken()
	status, out := api(t, w, tok, http.MethodGet, "/api/v1/queue?limit=3&offset=3", nil)
	if status != http.StatusOK || out["total"] != 7.0 || out["limit"] != 3.0 || out["offset"] != 3.0 || out["version"] != Version {
		t.Fatalf("queue page: %d %v", status, out)
	}
	prof := out["profiles"].([]any)[0].(map[string]any)
	svc := prof["services"].([]any)[0].(map[string]any)
	got := svc["items"].([]any)
	if svc["total"] != 7.0 || len(got) != 3 || got[0].(map[string]any)["username"] != "apipg3" || prof["counts"].(map[string]any)["new"] != 7.0 {
		t.Fatalf("queue page items: %v", prof)
	}
	if status, out := api(t, w, tok, http.MethodGet, "/api/v1/queue", nil); status != http.StatusOK || out["limit"] != 50.0 || out["offset"] != 0.0 || out["total"] != 7.0 {
		t.Fatalf("queue default: %d %v", status, out)
	}
	status, out = api(t, w, tok, http.MethodGet, "/api/v1/search?email=SAME@example.org&limit=2&offset=6", nil)
	if status != http.StatusOK || out["total"] != 7.0 || out["limit"] != 2.0 || out["offset"] != 6.0 || len(out["requests"].([]any)) != 1 {
		t.Fatalf("search page: %d %v", status, out)
	}
	if status, out := api(t, w, tok, http.MethodGet, "/api/v1/search?email=nobody@example.org", nil); status != http.StatusOK || out["total"] != 0.0 || out["requests"] == nil {
		t.Fatalf("search none: %d %v", status, out)
	}
	for _, q := range []string{"/api/v1/queue?limit=0", "/api/v1/queue?limit=201", "/api/v1/queue?offset=-1", "/api/v1/queue?offset=x", "/api/v1/search?email=a@b.org&limit=500", "/api/v1/audit?offset=1000001"} {
		if status, out := api(t, w, tok, http.MethodGet, q, nil); status != http.StatusBadRequest || out["error"] != "bad_parameter" || out["message"] == "" {
			t.Errorf("%s: %d %v", q, status, out)
		}
	}
}

// The log is cut in SQL: newest first, the total over the profiles asked for only.
func TestAuditLogPagesInSQL(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	mine, other := "pg-"+uniq(), "pg-"+uniq()
	add := func(profile string, n int) {
		for i := range n {
			if _, err := w.srv.db.pool.Exec(ctx, `INSERT INTO audit_log (actor_id, actor_acct, profile, service, request_id, username, action, result) VALUES ('1', 'guto', $1, 's', $2, 'u', 'approve', 'ok')`, profile, fmt.Sprint(i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(mine, 5)
	add(other, 2)
	if n, err := w.srv.db.auditCount(ctx, []string{mine}); err != nil || n != 5 {
		t.Fatalf("count: %d %v", n, err)
	}
	for _, c := range []struct {
		limit, offset, n int
		first            string
	}{{2, 0, 2, "4"}, {2, 2, 2, "2"}, {2, 4, 1, "0"}, {2, 10, 0, ""}} {
		list, err := w.srv.db.auditLog(ctx, []string{mine}, c.limit, c.offset)
		if err != nil || len(list) != c.n || (c.n > 0 && list[0].RequestID != c.first) {
			t.Errorf("limit %d offset %d: %v %+v", c.limit, c.offset, err, list)
		}
		for _, e := range list {
			if e.Profile != mine {
				t.Errorf("another profile's entry: %+v", e)
			}
		}
	}
}

// The log's page and API count only the profiles the role sees.
func TestAuditPagesOverVisibleProfiles(t *testing.T) {
	w := newWorld(t)
	smallPages(t, 2)
	b := w.login("p1") // Protetores: the bolha profile only
	tok := b.readToken()
	_, before := api(t, w, tok, http.MethodGet, "/api/v1/audit?limit=1", nil)
	ctx := context.Background()
	for i, profile := range []string{"bolha", "gcn", "bolha", "gcn", "bolha"} {
		if _, err := w.srv.db.pool.Exec(ctx, `INSERT INTO audit_log (actor_id, actor_acct, profile, service, request_id, username, action, result) VALUES ('1', 'guto', $1, 's', $2, $3, 'approve', 'ok')`, profile, fmt.Sprint(i), fmt.Sprintf("audpg%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	status, out := api(t, w, tok, http.MethodGet, "/api/v1/audit?limit=2&offset=0", nil)
	entries, _ := out["entries"].([]any)
	if status != http.StatusOK || out["total"] != before["total"].(float64)+3 || out["limit"] != 2.0 || out["offset"] != 0.0 || len(entries) != 2 ||
		entries[0].(map[string]any)["username"] != "audpg4" || entries[1].(map[string]any)["username"] != "audpg2" {
		t.Fatalf("audit page: %d %v", status, out)
	}
	total := int(out["total"].(float64))
	_, _, page := b.do(http.MethodGet, "/audit", nil)
	if !strings.Contains(page, fmt.Sprintf("Showing 1–2 of %d", total)) || !strings.Contains(page, `href="/audit?page=2" rel="next"`) || !strings.Contains(page, "@audpg4") || strings.Contains(page, "@audpg0") || strings.Contains(page, "@audpg3") {
		t.Fatalf("audit page 1 (total %d): %s", total, page)
	}
	if _, _, page := b.do(http.MethodGet, "/audit?page=2", nil); !strings.Contains(page, "@audpg0") || strings.Contains(page, "@audpg1") {
		t.Fatal("audit page 2")
	}
}
