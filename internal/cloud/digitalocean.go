package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

type digitalOcean struct{ rest }

func (d *digitalOcean) About() About {
	return About{ID: DigitalOcean, Title: "DigitalOcean", TokenPage: "https://cloud.digitalocean.com/account/api/tokens",
		TokenRights: "the scopes droplet:create, droplet:read, droplet:delete, image:read, regions:read, sizes:read, tag:create and tag:read", StaticNetwork: true}
}

// links are the same in every list.
type links struct {
	Pages struct{ Next string }
}

func (d *digitalOcean) Sizes(ctx context.Context, token string) ([]Size, error) {
	cities := map[string]string{}
	for page := 1; page != 0; {
		var in struct {
			Regions []struct {
				Slug, Name string
				Available  bool
			}
			Links links
		}
		if err := d.call(ctx, token, http.MethodGet, "/regions?per_page=200&page="+strconv.Itoa(page), nil, &in); err != nil {
			return nil, err
		}
		for _, r := range in.Regions {
			if r.Available {
				cities[r.Slug] = r.Name
			}
		}
		page = next(in.Links, page)
	}
	var out []Size
	for page := 1; page != 0; {
		var in struct {
			Sizes []struct {
				Slug        string
				Memory      int
				VCPUs       int
				Disk        int
				Monthly     float64 `json:"price_monthly"`
				Hourly      float64 `json:"price_hourly"`
				Regions     []string
				Available   bool
				Description string
				GPU         *struct{ Count int } `json:"gpu_info"`
			}
			Links links
		}
		if err := d.call(ctx, token, http.MethodGet, "/sizes?per_page=200&page="+strconv.Itoa(page), nil, &in); err != nil {
			return nil, err
		}
		for _, t := range in.Sizes {
			if !t.Available || t.GPU != nil {
				continue
			}
			s := Size{ID: t.Slug, Cores: t.VCPUs, Dedicated: t.Slug[0] != 's', MemoryMiB: t.Memory, DiskGB: t.Disk, System: "x86_64-linux"}
			for _, r := range t.Regions {
				if city, ok := cities[r]; ok {
					s.Offers = append(s.Offers, Offer{r, city, t.Monthly, t.Hourly, "USD"})
				}
			}
			out = append(out, s)
		}
		page = next(in.Links, page)
	}
	return byPrice(out), nil
}

func next(l links, page int) int {
	if l.Pages.Next == "" {
		return 0
	}
	return page + 1
}

type droplet struct {
	ID       int64
	Name     string
	Status   string
	Created  time.Time `json:"created_at"`
	Networks struct {
		V4 []struct {
			IP   string `json:"ip_address"`
			Type string
		}
	}
}

func (x droplet) server() Server {
	out := Server{ID: strconv.FormatInt(x.ID, 10), Name: x.Name, Running: x.Status == "active", Created: x.Created}
	for _, n := range x.Networks.V4 {
		if n.Type == "public" {
			out.IP = n.IP
		}
	}
	return out
}

func tagName(tag string) string { return "nixplore:" + tag }

func (d *digitalOcean) Create(ctx context.Context, token string, r Request) (Server, error) {
	var out struct{ Droplet droplet }
	err := d.call(ctx, token, http.MethodPost, "/droplets", map[string]any{"name": r.Name, "size": r.Size, "region": r.Location, "image": "ubuntu-24-04-x64",
		"user_data": r.Script, "tags": []string{tagName(r.Tag)}, "ipv6": true, "with_droplet_agent": false}, &out)
	if err == nil && out.Droplet.ID == 0 {
		err = fmt.Errorf("%s did not say which server it created", d.title)
	}
	return out.Droplet.server(), err
}

func (d *digitalOcean) Server(ctx context.Context, token, id string) (Server, error) {
	var out struct{ Droplet droplet }
	err := d.call(ctx, token, http.MethodGet, "/droplets/"+url.PathEscape(id), nil, &out)
	return out.Droplet.server(), err
}

func (d *digitalOcean) Delete(ctx context.Context, token, id string) error {
	err := d.call(ctx, token, http.MethodDelete, "/droplets/"+url.PathEscape(id), nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (d *digitalOcean) List(ctx context.Context, token, tag string) ([]Server, error) {
	var out []Server
	for page := 1; page != 0; {
		var in struct {
			Droplets []droplet
			Links    links
		}
		q := url.Values{"tag_name": {tagName(tag)}, "per_page": {"200"}, "page": {strconv.Itoa(page)}}
		if err := d.call(ctx, token, http.MethodGet, "/droplets?"+q.Encode(), nil, &in); err != nil {
			return nil, err
		}
		for _, x := range in.Droplets {
			if !slices.ContainsFunc(out, func(s Server) bool { return s.ID == strconv.FormatInt(x.ID, 10) }) {
				out = append(out, x.server())
			}
		}
		page = next(in.Links, page)
	}
	return out, nil
}
