package fetcher

import "fmt"

type Registry struct {
	sites map[string]Site
}

func NewRegistry() *Registry {
	return &Registry{sites: make(map[string]Site)}
}

func (r *Registry) Register(s Site) {
	r.sites[s.ID()] = s
}

func (r *Registry) Get(id string) (Site, error) {
	s, ok := r.sites[id]
	if !ok {
		return nil, fmt.Errorf("unknown site: %q", id)
	}
	return s, nil
}

func (r *Registry) List() []Site {
	sites := make([]Site, 0, len(r.sites))
	for _, s := range r.sites {
		sites = append(sites, s)
	}
	return sites
}
