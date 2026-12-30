package dispatcher

//go:generate go run github.com/xtls/xray-core/common/errors/errorgen

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/wyx2685/v2node/common/counter"
	"github.com/wyx2685/v2node/common/probeaudit"
	"github.com/wyx2685/v2node/common/rate"
	"github.com/wyx2685/v2node/limiter"

	"github.com/xtls/xray-core/app/dispatcher"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/common/errors"
	"github.com/xtls/xray-core/common/log"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/dns"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/policy"
	"github.com/xtls/xray-core/features/routing"
	routing_session "github.com/xtls/xray-core/features/routing/session"
	"github.com/xtls/xray-core/features/stats"
	"github.com/xtls/xray-core/transport"
	"github.com/xtls/xray-core/transport/internet/stat"
	xtls "github.com/xtls/xray-core/transport/internet/tls"
	"github.com/xtls/xray-core/transport/pipe"
)

var errSniffingTimeout = errors.New("timeout on sniffing")

type cachedReader struct {
	sync.Mutex
	reader buf.TimeoutReader
	cache  buf.MultiBuffer
}

func (r *cachedReader) Cache(b *buf.Buffer, deadline time.Duration) error {
	mb, err := r.reader.ReadMultiBufferTimeout(deadline)
	if err != nil {
		return err
	}
	r.Lock()
	if !mb.IsEmpty() {
		if r.cache == nil {
			r.cache = mb
		} else {
			r.cache, _ = buf.MergeMulti(r.cache, mb)
		}
	}
	b.Clear()
	rawBytes := b.Extend(min(r.cache.Len(), b.Cap()))
	n := r.cache.Copy(rawBytes)
	b.Resize(0, int32(n))
	r.Unlock()
	return nil
}

func (r *cachedReader) readInternal() buf.MultiBuffer {
	r.Lock()
	defer r.Unlock()

	if r.cache != nil && !r.cache.IsEmpty() {
		mb := r.cache
		r.cache = nil
		return mb
	}

	return nil
}

func (r *cachedReader) ReadMultiBuffer() (buf.MultiBuffer, error) {
	mb := r.readInternal()
	if mb != nil {
		return mb, nil
	}

	return r.reader.ReadMultiBuffer()
}

func (r *cachedReader) ReadMultiBufferTimeout(timeout time.Duration) (buf.MultiBuffer, error) {
	mb := r.readInternal()
	if mb != nil {
		return mb, nil
	}

	return r.reader.ReadMultiBufferTimeout(timeout)
}

func (r *cachedReader) Interrupt() {
	r.Lock()
	if r.cache != nil {
		r.cache = buf.ReleaseMulti(r.cache)
	}
	r.Unlock()
	if p, ok := r.reader.(*pipe.Reader); ok {
		p.Interrupt()
	}
}

// DefaultDispatcher is a default implementation of Dispatcher.
type DefaultDispatcher struct {
	ohm               outbound.Manager
	router            routing.Router
	policy            policy.Manager
	stats             stats.Manager
	fdns              dns.FakeDNSEngine
	Counter           sync.Map
	LinkManagers      sync.Map // map[string]*LinkManager
	ProbeObservers    sync.Map // map[string]ProbeObserver
	ProbePolicies     sync.Map // map[string]func() *probeaudit.Policy
	EvidenceObservers sync.Map // map[string]EvidenceObserver
}

type ProbeObserver func(user, source, target, sniffed, network string, port uint16, at time.Time, meta probeaudit.Metadata)
type EvidenceObserver func(user, source string, sourcePort uint16, target, sniffed, network string, targetPort uint16, at time.Time)

type probeCapture struct {
	policy       *probeaudit.Policy
	requested    string
	port         uint16
	clientDigest string
	outerJA4     string
	innerJA4     string
	needsInner   bool
}

func (d *DefaultDispatcher) newProbeCapture(ctx context.Context, destination net.Destination) *probeCapture {
	inbound := session.InboundFromContext(ctx)
	if inbound == nil || inbound.User == nil || destination.Address == nil {
		return nil
	}
	if _, ok := d.ProbeObservers.Load(inbound.Tag); !ok {
		return nil
	}
	value, ok := d.ProbePolicies.Load(inbound.Tag)
	if !ok {
		return nil
	}
	policy := value.(func() *probeaudit.Policy)()
	if policy == nil {
		return nil
	}
	c := &probeCapture{policy: policy, requested: probeAddress(destination.Address), port: uint16(destination.Port)}
	if content := session.ContentFromContext(ctx); content != nil {
		c.clientDigest = content.Attribute("probe_anytls_client_digest")
	}
	host, _ := policy.Target(c.requested, "", c.port)
	if host != "" || policy.NeedsOuter(c.clientDigest) {
		if conn, ok := stat.TryUnwrapStatsConn(inbound.Conn).(*xtls.Conn); ok {
			c.outerJA4, _ = conn.ProbeJA4()
		}
	}
	c.needsInner = policy.NeedsInner(c.clientDigest, c.outerJA4)
	return c
}

func (c *probeCapture) inspect(payload []byte, result SniffResult) {
	if c == nil || c.innerJA4 != "" {
		return
	}
	sniffed := ""
	if result != nil {
		sniffed = result.Domain()
	}
	host, _ := c.policy.Target(c.requested, sniffed, c.port)
	if host == "" && !c.needsInner {
		return
	}
	c.innerJA4, _ = probeaudit.InnerJA4(payload)
}

func (d *DefaultDispatcher) probeInnerCandidate(ctx context.Context) bool {
	inbound := session.InboundFromContext(ctx)
	if inbound == nil || inbound.User == nil {
		return false
	}
	if _, ok := d.ProbeObservers.Load(inbound.Tag); !ok {
		return false
	}
	content := session.ContentFromContext(ctx)
	if content == nil || content.Attribute("probe_anytls_client_0011") != "match" {
		return false
	}
	if conn, ok := stat.TryUnwrapStatsConn(inbound.Conn).(*xtls.Conn); ok {
		fingerprint, available := conn.ProbeJA4()
		return available && fingerprint == probeaudit.ExampleOuterJA4
	}
	return false
}

func (d *DefaultDispatcher) observeProbe(ctx context.Context, destination net.Destination, sniffed string, innerMatch bool, capture *probeCapture) {
	inbound := session.InboundFromContext(ctx)
	if inbound == nil || inbound.User == nil || inbound.Source.Address == nil || destination.Address == nil {
		return
	}
	evidence, hasEvidence := d.EvidenceObservers.Load(inbound.Tag)
	observer, ok := d.ProbeObservers.Load(inbound.Tag)
	if !hasEvidence && !ok {
		return
	}
	requested := probeAddress(destination.Address)
	port := uint16(destination.Port)
	var source string
	if hasEvidence {
		source = probeAddress(inbound.Source.Address)
		evidence.(EvidenceObserver)(inbound.User.Email, source, uint16(inbound.Source.Port), requested, sniffed, destination.Network.SystemString(), port, time.Now())
	}
	if !ok {
		return
	}
	selected := false
	if capture == nil {
		selected = probeaudit.Selected(requested, sniffed, port)
	}
	meta := probeaudit.Metadata{ClientName: "unknown"}
	if capture != nil {
		host, _ := capture.policy.Target(requested, sniffed, port)
		selected = host != ""
		meta.Policy = capture.policy
		meta.ClientDigest = capture.clientDigest
		meta.OuterJA4, meta.InnerJA4 = capture.outerJA4, capture.innerJA4
	}
	if content := session.ContentFromContext(ctx); content != nil {
		if status := content.Attribute("probe_anytls_client_name"); status == "present" || status == "absent" {
			meta.ClientName = status
		}
		if capture == nil {
			meta.AnyTLS0011 = content.Attribute("probe_anytls_client_0011") == "match"
		}
	}
	if conn, ok := stat.TryUnwrapStatsConn(inbound.Conn).(*xtls.Conn); ok {
		if capture != nil && selected && meta.OuterJA4 == "" {
			meta.OuterJA4, _ = conn.ProbeJA4()
		}
		if capture != nil {
			meta.MatchedRules = capture.policy.Match(meta.ClientDigest, meta.OuterJA4, meta.InnerJA4)
		}
		if !selected && meta.ClientName != "absent" && !innerMatch && len(meta.MatchedRules) == 0 {
			return
		}
		if hello, available := conn.ProbeHello(); available {
			meta.TLSConnectionID, meta.TLSHelloHash, meta.TLSHelloLimited = hello.ConnectionID, hello.Fingerprint, hello.Truncated
		}
		if meta.TLSConnectionID == "" || meta.TLSHelloLimited {
			meta.MatchedRules = nil
		}
		if meta.AnyTLS0011 {
			fingerprint, available := conn.ProbeJA4()
			meta.OuterJA4Match = available && fingerprint == probeaudit.ExampleOuterJA4
			meta.InnerJA4Match = meta.OuterJA4Match && innerMatch
		}
	}
	if !selected && ((meta.ClientName != "absent" && !meta.TripleMatch() && len(meta.MatchedRules) == 0) || meta.TLSConnectionID == "" || meta.TLSHelloHash == "") {
		return
	}
	if !hasEvidence {
		source = probeAddress(inbound.Source.Address)
	}
	observer.(ProbeObserver)(
		inbound.User.Email, source, requested, sniffed,
		destination.Network.SystemString(), port, time.Now(), meta)
}

func probeAddress(address net.Address) string {
	if address.Family().IsIP() {
		return address.IP().String()
	}
	return address.Domain()
}

func init() {
	common.Must(common.RegisterConfig((*Config)(nil), func(ctx context.Context, config interface{}) (interface{}, error) {
		d := new(DefaultDispatcher)
		if err := core.RequireFeatures(ctx, func(om outbound.Manager, router routing.Router, pm policy.Manager, sm stats.Manager, dc dns.Client) error {
			core.OptionalFeatures(ctx, func(fdns dns.FakeDNSEngine) {
				d.fdns = fdns
			})
			return d.Init(config.(*Config), om, router, pm, sm)
		}); err != nil {
			return nil, err
		}
		return d, nil
	}))
}

// Init initializes DefaultDispatcher.
func (d *DefaultDispatcher) Init(config *Config, om outbound.Manager, router routing.Router, pm policy.Manager, sm stats.Manager) error {
	d.ohm = om
	d.router = router
	d.policy = pm
	d.stats = sm
	return nil
}

// Type implements common.HasType.
func (*DefaultDispatcher) Type() interface{} {
	return routing.DispatcherType()
}

// Start implements common.Runnable.
func (*DefaultDispatcher) Start() error {
	return nil
}

// Close implements common.Closable.
func (*DefaultDispatcher) Close() error { return nil }

func (d *DefaultDispatcher) getLink(ctx context.Context) (*transport.Link, *transport.Link, *limiter.Lease, error) {
	opt := pipe.OptionsFromContext(ctx)
	uplinkReader, uplinkWriter := pipe.New(opt...)
	downlinkReader, downlinkWriter := pipe.New(opt...)

	inboundLink := &transport.Link{
		Reader: downlinkReader,
		Writer: uplinkWriter,
	}

	outboundLink := &transport.Link{
		Reader: uplinkReader,
		Writer: downlinkWriter,
	}

	sessionInbound := session.InboundFromContext(ctx)
	var user *protocol.MemoryUser
	if sessionInbound != nil {
		user = sessionInbound.User
	}

	var lease *limiter.Lease
	var limit *limiter.Limiter
	var err error
	if user != nil && len(user.Email) > 0 {
		limit, err = limiter.GetLimiter(sessionInbound.Tag)
		if err != nil {
			errors.LogInfo(ctx, "get limiter ", sessionInbound.Tag, " error: ", err)
			common.Close(outboundLink.Writer)
			common.Close(inboundLink.Writer)
			common.Interrupt(outboundLink.Reader)
			common.Interrupt(inboundLink.Reader)
			return nil, nil, nil, errors.New("get limiter ", sessionInbound.Tag, " error: ", err)
		}
		// Speed Limit and Device Limit
		w, reject, device, stream := limit.OpenDevice(user.Email,
			sessionInbound.Source.Address.IP().String(),
			sessionInbound.Source.Network == net.Network_TCP)
		if reject {
			errors.LogInfo(ctx, "Limited ", user.Email, " by conn or ip")
			common.Close(outboundLink.Writer)
			common.Close(inboundLink.Writer)
			common.Interrupt(outboundLink.Reader)
			common.Interrupt(inboundLink.Reader)
			return nil, nil, nil, errors.New("Limited ", user.Email, " by conn or ip")
		}
		lease = stream
		lmloaded, ok := d.LinkManagers.Load(user.Email)
		if !ok {
			lmloaded, _ = d.LinkManagers.LoadOrStore(user.Email, &LinkManager{
				links: make(map[*ManagedWriter]buf.Reader),
			})
		}
		lm := lmloaded.(*LinkManager)
		managedWriter := &ManagedWriter{
			writer:  uplinkWriter,
			manager: lm,
		}
		if !lm.AddLink(managedWriter, outboundLink.Reader) {
			lease.Release()
			common.Close(outboundLink.Writer)
			common.Close(inboundLink.Writer)
			common.Interrupt(outboundLink.Reader)
			common.Interrupt(inboundLink.Reader)
			return nil, nil, nil, errors.New("user connection was closed")
		}
		inboundLink.Writer = managedWriter
		if w != nil {
			sessionInbound.CanSpliceCopy = 3
			inboundLink.Writer = rate.NewRateLimitWriter(inboundLink.Writer, w)
			outboundLink.Writer = rate.NewRateLimitWriter(outboundLink.Writer, w)
		}
		c, ok := d.Counter.Load(sessionInbound.Tag)
		if !ok {
			c, _ = d.Counter.LoadOrStore(sessionInbound.Tag, counter.NewTrafficCounter())
		}
		t := c.(*counter.TrafficCounter)

		ts := t.GetCounter(user.Email)
		upcounter := &counter.XrayTrafficCounter{V: &ts.UpCounter, Device: device}
		downcounter := &counter.XrayTrafficCounter{V: &ts.DownCounter, Device: device}
		inboundLink.Writer = &dispatcher.SizeStatWriter{
			Counter: upcounter,
			Writer:  inboundLink.Writer,
		}
		outboundLink.Writer = &dispatcher.SizeStatWriter{
			Counter: downcounter,
			Writer:  outboundLink.Writer,
		}
	}

	return inboundLink, outboundLink, lease, nil
}

func (d *DefaultDispatcher) shouldOverride(ctx context.Context, result SniffResult, request session.SniffingRequest, destination net.Destination) bool {
	if h, ok := result.(interface{ HasECH() bool }); ok && h.HasECH() {
		return false
	}
	domain := result.Domain()
	if domain == "" {
		return false
	}
	if request.ExcludeForDomain != nil && request.ExcludeForDomain.MatchAny(strings.ToLower(domain)) {
		return false
	}
	if request.ExcludeForIP != nil && destination.Address.Family().IsIP() && request.ExcludeForIP.Match(destination.Address.IP()) {
		return false
	}
	protocolString := result.Protocol()
	if resComp, ok := result.(SnifferResultComposite); ok {
		protocolString = resComp.ProtocolForDomainResult()
	}
	for _, p := range request.OverrideDestinationForProtocol {
		if strings.HasPrefix(protocolString, p) || strings.HasPrefix(p, protocolString) {
			return true
		}
		if fkr0, ok := d.fdns.(dns.FakeDNSEngineRev0); ok && protocolString != "bittorrent" && p == "fakedns" &&
			destination.Address.Family().IsIP() && fkr0.IsIPInIPPool(destination.Address) {
			errors.LogInfo(ctx, "Using sniffer ", protocolString, " since the fake DNS missed")
			return true
		}
		if resultSubset, ok := result.(SnifferIsProtoSubsetOf); ok {
			if resultSubset.IsProtoSubsetOf(p) {
				return true
			}
		}
	}

	return false
}

// Dispatch implements routing.Dispatcher.
func (d *DefaultDispatcher) Dispatch(ctx context.Context, destination net.Destination) (*transport.Link, error) {
	if !destination.IsValid() {
		panic("Dispatcher: Invalid destination.")
	}
	outbounds := session.OutboundsFromContext(ctx)
	if len(outbounds) == 0 {
		outbounds = []*session.Outbound{{}}
		ctx = session.ContextWithOutbounds(ctx, outbounds)
	}
	ob := outbounds[len(outbounds)-1]
	ob.OriginalTarget = destination
	ob.Target = destination
	content := session.ContentFromContext(ctx)
	if content == nil {
		content = new(session.Content)
		ctx = session.ContextWithContent(ctx, content)
	}
	sniffingRequest := content.SniffingRequest
	inbound, outbound, lease, err := d.getLink(ctx)
	if err != nil {
		return nil, err
	}
	capture := d.newProbeCapture(ctx, destination)
	if !sniffingRequest.Enabled {
		d.observeProbe(ctx, destination, "", false, capture)
		go func() { defer lease.Release(); d.routedDispatch(ctx, outbound, destination) }()
	} else {
		go func() {
			defer lease.Release()
			cReader := &cachedReader{
				reader: outbound.Reader.(*pipe.Reader),
			}
			outbound.Reader = cReader
			innerMatch := false
			var innerMatchPtr *bool
			if capture == nil && destination.Network == net.Network_TCP && d.probeInnerCandidate(ctx) {
				innerMatchPtr = &innerMatch
			}
			result, err := sniffer(ctx, cReader, sniffingRequest.MetadataOnly, destination.Network, innerMatchPtr, capture)
			if err == nil {
				content.Protocol = result.Protocol()
			}
			sniffed := ""
			if err == nil {
				sniffed = result.Domain()
			}
			d.observeProbe(ctx, ob.OriginalTarget, sniffed, innerMatch, capture)
			if err == nil && d.shouldOverride(ctx, result, sniffingRequest, destination) {
				domain := result.Domain()
				errors.LogInfo(ctx, "sniffed domain: ", domain)
				destination.Address = net.ParseAddress(domain)
				protocol := result.Protocol()
				if resComp, ok := result.(SnifferResultComposite); ok {
					protocol = resComp.ProtocolForDomainResult()
				}
				isFakeIP := false
				if fkr0, ok := d.fdns.(dns.FakeDNSEngineRev0); ok && ob.Target.Address.Family().IsIP() && fkr0.IsIPInIPPool(ob.Target.Address) {
					isFakeIP = true
				}
				if sniffingRequest.RouteOnly && protocol != "fakedns" && protocol != "fakedns+others" && !isFakeIP {
					ob.RouteTarget = destination
				} else {
					ob.Target = destination
				}
			}
			d.routedDispatch(ctx, outbound, destination)
		}()
	}
	return inbound, nil
}

func timedReader(r buf.Reader) buf.TimeoutReader {
	if timed, ok := r.(buf.TimeoutReader); ok {
		return timed
	}
	return &buf.TimeoutWrapperReader{Reader: r}
}

// DispatchLink implements routing.Dispatcher.
func (d *DefaultDispatcher) DispatchLink(ctx context.Context, destination net.Destination, outbound *transport.Link) error {
	if !destination.IsValid() {
		return errors.New("Dispatcher: Invalid destination.")
	}
	outbounds := session.OutboundsFromContext(ctx)
	if len(outbounds) == 0 {
		outbounds = []*session.Outbound{{}}
		ctx = session.ContextWithOutbounds(ctx, outbounds)
	}
	ob := outbounds[len(outbounds)-1]
	ob.OriginalTarget = destination
	ob.Target = destination
	content := session.ContentFromContext(ctx)
	if content == nil {
		content = new(session.Content)
		ctx = session.ContextWithContent(ctx, content)
	}

	sessionInbound := session.InboundFromContext(ctx)
	var user *protocol.MemoryUser
	if sessionInbound != nil {
		user = sessionInbound.User
	}

	var limit *limiter.Limiter
	var err error
	if user != nil && len(user.Email) > 0 {
		limit, err = limiter.GetLimiter(sessionInbound.Tag)
		if err != nil {
			errors.LogInfo(ctx, "get limiter ", sessionInbound.Tag, " error: ", err)
			common.Close(outbound.Writer)
			common.Interrupt(outbound.Reader)
			return errors.New("get limiter ", sessionInbound.Tag, " error: ", err)
		}
		// Speed Limit and Device Limit
		w, reject, device, stream := limit.OpenDevice(user.Email,
			sessionInbound.Source.Address.IP().String(),
			sessionInbound.Source.Network == net.Network_TCP)
		if reject {
			errors.LogInfo(ctx, "Limited ", user.Email, " by conn or ip")
			common.Close(outbound.Writer)
			common.Interrupt(outbound.Reader)
			return errors.New("Limited ", user.Email, " by conn or ip")
		}
		defer stream.Release()
		lmloaded, ok := d.LinkManagers.Load(user.Email)
		if !ok {
			lmloaded, _ = d.LinkManagers.LoadOrStore(user.Email, &LinkManager{
				links: make(map[*ManagedWriter]buf.Reader),
			})
		}
		lm := lmloaded.(*LinkManager)
		managedWriter := &ManagedWriter{
			writer:  outbound.Writer,
			manager: lm,
		}
		outbound.Writer = managedWriter
		if w != nil {
			sessionInbound.CanSpliceCopy = 3
			outbound.Writer = rate.NewRateLimitWriter(outbound.Writer, w)
		}
		c, ok := d.Counter.Load(sessionInbound.Tag)
		if !ok {
			c, _ = d.Counter.LoadOrStore(sessionInbound.Tag, counter.NewTrafficCounter())
		}
		t := c.(*counter.TrafficCounter)

		ts := t.GetCounter(user.Email)
		downcounter := &counter.XrayTrafficCounter{V: &ts.DownCounter, Device: device}
		outbound.Reader = &CounterReader{
			Reader:  timedReader(outbound.Reader),
			Counter: &ts.UpCounter, Device: device,
		}
		if !lm.AddLink(managedWriter, outbound.Reader) {
			common.Close(outbound.Writer)
			common.Interrupt(outbound.Reader)
			return errors.New("user connection was closed")
		}
		outbound.Writer = &dispatcher.SizeStatWriter{
			Counter: downcounter,
			Writer:  outbound.Writer,
		}
	}

	sniffingRequest := content.SniffingRequest
	capture := d.newProbeCapture(ctx, destination)
	if !sniffingRequest.Enabled {
		d.observeProbe(ctx, destination, "", false, capture)
		d.routedDispatch(ctx, outbound, destination)
	} else {
		cReader := &cachedReader{
			reader: outbound.Reader.(buf.TimeoutReader),
		}
		outbound.Reader = cReader
		innerMatch := false
		var innerMatchPtr *bool
		if capture == nil && destination.Network == net.Network_TCP && d.probeInnerCandidate(ctx) {
			innerMatchPtr = &innerMatch
		}
		result, err := sniffer(ctx, cReader, sniffingRequest.MetadataOnly, destination.Network, innerMatchPtr, capture)
		if err == nil {
			content.Protocol = result.Protocol()
		}
		sniffed := ""
		if err == nil {
			sniffed = result.Domain()
		}
		d.observeProbe(ctx, ob.OriginalTarget, sniffed, innerMatch, capture)
		if err == nil && d.shouldOverride(ctx, result, sniffingRequest, destination) {
			domain := result.Domain()
			errors.LogInfo(ctx, "sniffed domain: ", domain)
			destination.Address = net.ParseAddress(domain)
			protocol := result.Protocol()
			if resComp, ok := result.(SnifferResultComposite); ok {
				protocol = resComp.ProtocolForDomainResult()
			}
			isFakeIP := false
			if fkr0, ok := d.fdns.(dns.FakeDNSEngineRev0); ok && fkr0.IsIPInIPPool(ob.Target.Address) {
				isFakeIP = true
			}
			if sniffingRequest.RouteOnly && protocol != "fakedns" && protocol != "fakedns+others" && !isFakeIP {
				ob.RouteTarget = destination
			} else {
				ob.Target = destination
			}
		}
		d.routedDispatch(ctx, outbound, destination)
	}

	return nil
}

func sniffer(ctx context.Context, cReader *cachedReader, metadataOnly bool, network net.Network, innerMatch *bool, capture *probeCapture) (SniffResult, error) {
	sniffer := NewSniffer(ctx)

	metaresult, metadataErr := sniffer.SniffMetadata(ctx)

	if metadataOnly {
		return metaresult, metadataErr
	}

	payload := buf.NewWithSize(32767)
	defer payload.Release()
	contentResult, contentErr := func() (SniffResult, error) {
		cacheDeadline := 200 * time.Millisecond
		totalAttempt := 0
		for {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
				cachingStartingTimeStamp := time.Now()
				err := cReader.Cache(payload, cacheDeadline)
				if err != nil {
					return nil, err
				}
				cachingTimeElapsed := time.Since(cachingStartingTimeStamp)
				cacheDeadline -= cachingTimeElapsed

				if !payload.IsEmpty() {
					if innerMatch != nil && !*innerMatch {
						*innerMatch = probeaudit.MatchInnerJA4(payload.Bytes())
					}
					result, err := sniffer.Sniff(ctx, payload.Bytes(), network)
					if capture != nil && network == net.Network_TCP {
						capture.inspect(payload.Bytes(), result)
					}
					switch err {
					case common.ErrNoClue: // No Clue: protocol not matches, and sniffer cannot determine whether there will be a match or not
						totalAttempt++
					case protocol.ErrProtoNeedMoreData: // Protocol Need More Data: protocol matches, but need more data to complete sniffing
						// in this case, do not add totalAttempt(allow to read until timeout)
					default:
						return result, err
					}
				} else {
					totalAttempt++
				}
				if totalAttempt >= 2 || cacheDeadline <= 0 {
					return nil, errSniffingTimeout
				}
			}
		}
	}()
	if contentErr != nil && metadataErr == nil {
		return metaresult, nil
	}
	if contentErr == nil && metadataErr == nil {
		return CompositeResult(metaresult, contentResult), nil
	}
	return contentResult, contentErr
}

func (d *DefaultDispatcher) routedDispatch(ctx context.Context, link *transport.Link, destination net.Destination) {
	outbounds := session.OutboundsFromContext(ctx)
	ob := outbounds[len(outbounds)-1]

	var handler outbound.Handler

	routingLink := routing_session.AsRoutingContext(ctx)
	inTag := routingLink.GetInboundTag()
	isPickRoute := 0
	if forcedOutboundTag := session.GetForcedOutboundTagFromContext(ctx); forcedOutboundTag != "" {
		ctx = session.SetForcedOutboundTagToContext(ctx, "")
		if h := d.ohm.GetHandler(forcedOutboundTag); h != nil {
			isPickRoute = 1
			errors.LogInfo(ctx, "taking platform initialized detour [", forcedOutboundTag, "] for [", destination, "]")
			handler = h
		} else {
			errors.LogError(ctx, "non existing tag for platform initialized detour: ", forcedOutboundTag)
			common.Close(link.Writer)
			common.Interrupt(link.Reader)
			return
		}
	} else if d.router != nil {
		if route, err := d.router.PickRoute(routingLink); err == nil {
			outTag := route.GetOutboundTag()
			if h := d.ohm.GetHandler(outTag); h != nil {
				isPickRoute = 2
				if route.GetRuleTag() == "" {
					errors.LogInfo(ctx, "taking detour [", outTag, "] for [", destination, "]")
				} else {
					errors.LogInfo(ctx, "Hit route rule: [", route.GetRuleTag(), "] so taking detour [", outTag, "] for [", destination, "]")
				}
				handler = h
			} else {
				errors.LogWarning(ctx, "non existing outTag: ", outTag)
				common.Close(link.Writer)
				common.Interrupt(link.Reader)
				return // DO NOT CHANGE: the traffic shouldn't be processed by default outbound if the specified outbound tag doesn't exist (yet), e.g., VLESS Reverse Proxy
			}
		} else {
			errors.LogInfo(ctx, "default route for ", destination)
		}
	}

	if handler == nil {
		handler = d.ohm.GetDefaultHandler()
	}

	if handler == nil {
		errors.LogInfo(ctx, "default outbound handler not exist")
		common.Close(link.Writer)
		common.Interrupt(link.Reader)
		return
	}

	ob.Tag = handler.Tag()
	if accessMessage := log.AccessMessageFromContext(ctx); accessMessage != nil {
		if tag := handler.Tag(); tag != "" {
			if inTag == "" {
				accessMessage.Detour = tag
			} else if isPickRoute == 1 {
				accessMessage.Detour = inTag + " ==> " + tag
			} else if isPickRoute == 2 {
				accessMessage.Detour = inTag + " -> " + tag
			} else {
				accessMessage.Detour = inTag + " >> " + tag
			}
		}
		log.Record(accessMessage)
	}

	handler.Dispatch(ctx, link)
}
