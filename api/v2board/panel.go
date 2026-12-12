package panel

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/go-resty/resty/v2"
	"github.com/wyx2685/v2node/conf"
)

// Panel is the interface for different panel's api.

type Client struct {
	client               *resty.Client
	trafficClient        *resty.Client
	evidenceClient       *resty.Client
	APIHost              string
	Token                string
	NodeId               int
	nodeEtag             string
	userEtag             string
	responseBodyHash     string
	UserList             *UserListBody
	AliveMap             *AliveMap
	anyTLSRejectHTTP     *bool
	anyTLSMaxPendingAuth uint32
}

func New(c *conf.NodeConfig) (*Client, error) {
	fallback := &panelFallbackState{}
	panelTransport := newPanelFallbackTransport(http.DefaultTransport.(*http.Transport), fallback)
	client := resty.New()
	client.SetTransport(panelTransport)
	client.SetRedirectPolicy(resty.NoRedirectPolicy())
	client.SetResponseBodyLimit(16 << 20)
	retryCount := conf.DefaultNodeRetryCount
	if c.RetryCount != nil {
		retryCount = *c.RetryCount
	}
	client.SetRetryCount(retryCount)
	client.SetHeader("User-Agent", fmt.Sprintf("v2node go-resty/%s (https://github.com/go-resty/resty)", resty.Version))
	if c.Timeout > 0 {
		client.SetTimeout(time.Duration(c.Timeout) * time.Second)
	} else {
		client.SetTimeout(time.Duration(conf.DefaultNodeTimeout) * time.Second)
	}
	client.OnError(func(req *resty.Request, err error) {
		var v *resty.ResponseError
		if errors.As(err, &v) {
			// v.Response contains the last response from the server
			// v.Err contains the original error
			logrus.Error(v.Err)
		}
	})
	client.SetBaseURL(c.APIHost)
	// set params
	client.SetQueryParams(map[string]string{
		"node_type": "v2node",
		"node_id":   strconv.Itoa(c.NodeID),
		"token":     c.Key,
	})
	trafficClient := resty.New()
	trafficClient.SetTransport(panelTransport)
	trafficClient.SetBaseURL(c.APIHost)
	trafficClient.SetHeader("User-Agent", fmt.Sprintf("v2node go-resty/%s (https://github.com/go-resty/resty)", resty.Version))
	trafficClient.SetQueryParams(map[string]string{
		"node_type": "v2node",
		"node_id":   strconv.Itoa(c.NodeID),
		"token":     c.Key,
	})
	trafficClient.SetRetryCount(0)
	trafficClient.SetRedirectPolicy(resty.NoRedirectPolicy())
	if c.Timeout > 0 {
		trafficClient.SetTimeout(time.Duration(c.Timeout) * time.Second)
	} else {
		trafficClient.SetTimeout(time.Duration(conf.DefaultNodeTimeout) * time.Second)
	}
	evidenceClient := resty.New()
	evidenceClient.SetBaseURL(c.APIHost)
	evidenceClient.SetQueryParams(map[string]string{"node_type": "v2node", "node_id": strconv.Itoa(c.NodeID)})
	evidenceClient.SetRetryCount(0)
	evidenceClient.SetRedirectPolicy(resty.NoRedirectPolicy())
	evidenceClient.SetTimeout(5 * time.Second)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 2
	transport.MaxIdleConnsPerHost = 2
	transport.MaxConnsPerHost = 2
	transport.IdleConnTimeout = 60 * time.Second
	evidenceClient.SetTransport(newPanelFallbackTransport(transport, fallback))
	return &Client{
		client:               client,
		trafficClient:        trafficClient,
		evidenceClient:       evidenceClient,
		Token:                c.Key,
		APIHost:              c.APIHost,
		NodeId:               c.NodeID,
		UserList:             &UserListBody{},
		AliveMap:             &AliveMap{},
		anyTLSRejectHTTP:     c.AnyTLSRejectHTTP,
		anyTLSMaxPendingAuth: c.AnyTLSMaxPendingAuth,
	}, nil
}
