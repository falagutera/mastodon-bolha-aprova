package core

import (
	"context"
	"log"
	"sync"

	"gitlab.gutocarvalho.net/open/base/goweb/lookup"

	"gitlab.gutocarvalho.net/open/bolha/aprova/module"
)

// checkIPShared fails when the app acted against another account at the
// sign-up's IP. It is shown on the request page only, and can't be required.
const checkIPShared = "ip_shared"

// enrich runs the lookups for the page of one pending request, in parallel and
// within lookupTimeout. Whatever doesn't answer in time is shown as unavailable.
// Only buildRequest calls it, and only while the request is pending (rule 1).
func (s *Server) enrich(ctx context.Context, sess session, svc *service, q module.Request) (*lookup.Origin, []lookup.Breach, []lookup.Rep, *lookup.Domain) {
	ctx, cancel := context.WithTimeout(ctx, lookup.Timeout)
	defer cancel()
	var origin *lookup.Origin
	var breaches []lookup.Breach
	var rep []lookup.Rep
	var dom *lookup.Domain
	var wg sync.WaitGroup
	if q.IP != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if p := recover(); p != nil {
					log.Printf("lookups: origin: %v", p)
					if origin != nil {
						origin.SameIPDown, origin.SameIPSeen = true, false
					}
				}
			}()
			origin = s.lookups.Origin(ctx, q.IP)
			if origin == nil {
				return
			}
			finder, ok := svc.mod.(module.SameIP)
			if !ok {
				return
			}
			origin.Instance = svc.cfg.Name
			m, err := finder.SameIP(ctx, actorFor(sess, svc), q.ID, origin.IP)
			if err != nil {
				origin.SameIPDown = true
				return
			}
			origin.SameIP, origin.SameIPMore, origin.SameIPURL, origin.SameIPSeen = m.Counts, m.More, m.AdminURL, true
		}()
	}
	if s.lookups.AsksBreaches() && q.Email != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			breaches = s.lookups.Breaches(ctx, q.Email)
		}()
	}
	if s.lookups.AsksReputation() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep = s.lookups.Reputation(ctx, q.IP, q.Email)
		}()
	}
	if s.lookups.AsksDomain() && q.Email != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dom = s.lookups.Domain(ctx, q.Email)
		}()
	}
	wg.Wait()
	return origin, breaches, rep, dom
}
