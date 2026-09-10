package blossom

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpproxy"
)

// Client represents a Blossom client for interacting with a media server
type Client struct {
	mediaserver   string
	httpClient    *fasthttp.Client
	httpClientStd *http.Client
	signer        nostr.Signer
}

// NewClient creates a new Blossom client
func NewClient(mediaserver string, signer nostr.Signer) (*Client, error) {
	mediahint := nostr.NormalizeURL(mediaserver)
	if mediahint == "" {
		return nil, fmt.Errorf("invalid media server URL: %q", mediaserver)
	}
	mediaserver = "http" + mediahint[2:]

	fasthttpClient, httpStdClient := createHTTPClients()

	return &Client{
		mediaserver:   strings.TrimSuffix(mediaserver, "/") + "/",
		httpClient:    fasthttpClient,
		httpClientStd: httpStdClient,
		signer:        signer,
	}, nil
}

func createHTTPClients() (*fasthttp.Client, *http.Client) {
	d := fasthttpproxy.Dialer{
		Timeout:        10 * time.Second,
		ConnectTimeout: 10 * time.Second,
		TCPDialer: fasthttp.TCPDialer{
			Concurrency:      4096,
			DNSCacheDuration: time.Hour,
		},
		DialDualStack: true,
	}
	dialFunc, _ := d.GetDialFunc(true)

	fasthttpClient := &fasthttp.Client{
		MaxIdleConnDuration:           time.Hour,
		DisableHeaderNamesNormalizing: true,
		DisablePathNormalizing:        true,

		Name: "nl-b",

		Dial: dialFunc,
	}

	httpStdClient := &http.Client{
		Timeout: 5 * time.Minute,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
		},
	}

	return fasthttpClient, httpStdClient
}

// GetSigner returns the client's signer
func (c *Client) GetSigner() nostr.Signer {
	return c.signer
}

// GetMediaServer returns the client's media server URL
func (c *Client) GetMediaServer() string {
	return c.mediaserver
}
