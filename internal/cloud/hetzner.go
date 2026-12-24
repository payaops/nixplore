package cloud

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type hetzner struct{ rest }

func (h *hetzner) About() About {
	return About{ID: Hetzner, Title: "Hetzner Cloud", TokenPage: "https://console.hetzner.com/projects", TokenRights: "read and write access, in the security settings of a project"}
}

// amount is a price, which the API sends as text.
type amount struct {
	Gross string `json:"gross"`
}

func (a amount) value() float64 {
	v, _ := strconv.ParseFloat(a.Gross, 64)
	return v
}

type hetznerPrice struct {
	Location string `json:"location"`
	Hourly   amount `json:"price_hourly"`
	Monthly  amount `json:"price_monthly"`
}

func (h *hetzner) Sizes(ctx context.Context, token string) ([]Size, error) {
	var pricing struct {
		Pricing struct {
			Currency   string
			PrimaryIPs []struct {
				Type   string
				Prices []hetznerPrice
			} `json:"primary_ips"`
		}
	}
	if err := h.call(ctx, token, http.MethodGet, "/pricing", nil, &pricing); err != nil {
		return nil, err
	}
	address := map[string]hetznerPrice{} // an IPv4 address costs extra
	for _, x := range pricing.Pricing.PrimaryIPs {
		if x.Type == "ipv4" {
			for _, p := range x.Prices {
				address[p.Location] = p
			}
		}
	}
	var places struct {
		Locations []struct{ Name, City string }
	}
	if err := h.call(ctx, token, http.MethodGet, "/locations", nil, &places); err != nil {
		return nil, err
	}
	cities := map[string]string{}
	for _, l := range places.Locations {
		cities[l.Name] = l.City
	}
	var out []Size
	for page := 1; page != 0; {
		var in struct {
			Types []struct {
				Name         string
				Cores        float64
				Memory       float64
				Disk         float64
				Architecture string
				CPU          string `json:"cpu_type"`
				Prices       []hetznerPrice
				Locations    []struct {
					Name        string
					Available   bool
					Deprecation *struct {
						UnavailableAfter time.Time `json:"unavailable_after"`
					}
				}
			} `json:"server_types"`
			Meta struct {
				Pagination struct {
					Next *int `json:"next_page"`
				}
			}
		}
		if err := h.call(ctx, token, http.MethodGet, "/server_types?per_page=50&page="+strconv.Itoa(page), nil, &in); err != nil {
			return nil, err
		}
		for _, t := range in.Types {
			s := Size{ID: t.Name, Cores: int(t.Cores), Dedicated: t.CPU == "dedicated", MemoryMiB: int(math.Round(t.Memory * 1024)), DiskGB: int(t.Disk),
				System: map[string]string{"x86": "x86_64-linux", "arm": "aarch64-linux"}[t.Architecture]}
			open := map[string]bool{}
			for _, l := range t.Locations {
				open[l.Name] = l.Available && (l.Deprecation == nil || time.Now().Before(l.Deprecation.UnavailableAfter))
			}
			for _, p := range t.Prices {
				if open[p.Location] {
					ip := address[p.Location]
					s.Offers = append(s.Offers, Offer{p.Location, cities[p.Location], p.Monthly.value() + ip.Monthly.value(), p.Hourly.value() + ip.Hourly.value(), pricing.Pricing.Currency})
				}
			}
			out = append(out, s)
		}
		page = 0
		if in.Meta.Pagination.Next != nil {
			page = *in.Meta.Pagination.Next
		}
	}
	return byPrice(out), nil
}

type hetznerServer struct {
	ID      int64
	Name    string
	Status  string
	Created time.Time
	Net     struct {
		IPv4 *struct{ IP string }
	} `json:"public_net"`
}

func (s hetznerServer) server() Server {
	out := Server{ID: strconv.FormatInt(s.ID, 10), Name: s.Name, Running: s.Status == "running", Created: s.Created}
	if s.Net.IPv4 != nil {
		out.IP = s.Net.IPv4.IP
	}
	return out
}

func (h *hetzner) Create(ctx context.Context, token string, r Request) (Server, error) {
	var out struct{ Server hetznerServer }
	err := h.call(ctx, token, http.MethodPost, "/servers", map[string]any{"name": r.Name, "server_type": r.Size, "location": r.Location, "image": "ubuntu-24.04",
		"user_data": r.Script, "labels": map[string]string{"nixplore": r.Tag}, "public_net": map[string]bool{"enable_ipv4": true, "enable_ipv6": true}}, &out)
	if err == nil && out.Server.ID == 0 {
		err = fmt.Errorf("%s did not say which server it created", h.title)
	}
	return out.Server.server(), err
}

func (h *hetzner) Server(ctx context.Context, token, id string) (Server, error) {
	var out struct{ Server hetznerServer }
	err := h.call(ctx, token, http.MethodGet, "/servers/"+url.PathEscape(id), nil, &out)
	return out.Server.server(), err
}

func (h *hetzner) Delete(ctx context.Context, token, id string) error {
	err := h.call(ctx, token, http.MethodDelete, "/servers/"+url.PathEscape(id), nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (h *hetzner) List(ctx context.Context, token, tag string) ([]Server, error) {
	var out []Server
	for page := 1; page != 0; {
		var in struct {
			Servers []hetznerServer
			Meta    struct {
				Pagination struct {
					Next *int `json:"next_page"`
				}
			}
		}
		q := url.Values{"label_selector": {"nixplore=" + tag}, "per_page": {"50"}, "page": {strconv.Itoa(page)}}
		if err := h.call(ctx, token, http.MethodGet, "/servers?"+q.Encode(), nil, &in); err != nil {
			return nil, err
		}
		for _, s := range in.Servers {
			out = append(out, s.server())
		}
		page = 0
		if in.Meta.Pagination.Next != nil {
			page = *in.Meta.Pagination.Next
		}
	}
	return out, nil
}
