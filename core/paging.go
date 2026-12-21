package core

import (
	"net/http"
	"net/url"
	"strconv"

	gapi "gitlab.gutocarvalho.net/open/base/goweb/api"
)

// Lists come a page at a time. The panel takes ?page= (1-based) and shows panelPageSize
// rows; the API takes the standard ?limit=&offset= (goweb api.ParsePage: limit 1-200,
// default 50, offset 0-1,000,000, anything else is 400 bad_parameter) and answers total,
// limit and offset next to the list.
//
// The decision log is cut in SQL (LIMIT/OFFSET over audit_log_profile). Offset is safe
// there: the log is append-only (the app may only SELECT and INSERT) and ordered by its
// unique id, so a row written while someone reads pushes the older ones down one place,
// which can repeat a row on the next page but never skips one, and "page n of m" needs
// the offset anyway. The queue is not in the database: it is what each app answers as
// pending right now, so it is cut in memory, after the counts are made over all of it.

// panelPageSize is the rows per page on the panel (a variable so tests can lower it).
var panelPageSize = gapi.DefaultLimit

// pager is the "previous · showing x–y of z · next" line under a list.
type pager struct {
	Page, Pages      int
	From, To, Total  int
	Prev, Next       string // links, "" at either end
	offset, pageSize int
}

// pageParam reads ?page=; anything that is not a positive number is page 1.
func pageParam(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || n < 1 {
		return 1
	}
	return min(n, gapi.MaxOffset)
}

// newPager places page within the list (a page past the end, left open while the queue
// shrank, shows the last one) and builds its links on path, keeping the non-empty
// values of keep (the filters) and nothing else, so a flash isn't shown again.
func newPager(path string, keep url.Values, page, size, total int) pager {
	size = max(1, size)
	pages := max(1, (total+size-1)/size)
	page = max(1, min(page, pages))
	pg := pager{Page: page, Pages: pages, Total: total, offset: (page - 1) * size, pageSize: size}
	if total > 0 {
		pg.From, pg.To = pg.offset+1, min(pg.offset+size, total)
	}
	link := func(n int) string {
		q := url.Values{}
		for k, v := range keep {
			if len(v) > 0 && v[0] != "" {
				q.Set(k, v[0])
			}
		}
		if n > 1 {
			q.Set("page", strconv.Itoa(n))
		}
		if e := q.Encode(); e != "" {
			return path + "?" + e
		}
		return path
	}
	if page > 1 {
		pg.Prev = link(page - 1)
	}
	if page < pages {
		pg.Next = link(page + 1)
	}
	return pg
}

// queueTotal counts the items of every service of every profile.
func queueTotal(profiles []profileView) int {
	n := 0
	for _, p := range profiles {
		for _, sv := range p.Services {
			n += len(sv.Items)
		}
	}
	return n
}

// windowQueue keeps only the items in [offset, offset+limit) of the queue read in order
// (profile, service, oldest first), records each service's full count in Total first,
// and returns the count of all items.
func windowQueue(profiles []profileView, offset, limit int) int {
	offset, limit = max(0, offset), max(1, limit)
	i := 0
	for pi := range profiles {
		for si := range profiles[pi].Services {
			sv := &profiles[pi].Services[si]
			sv.Total = len(sv.Items)
			var kept []itemView
			for _, it := range sv.Items {
				if i >= offset && i < offset+limit {
					kept = append(kept, it)
				}
				i++
			}
			sv.Items = kept
		}
	}
	return i
}
