package pub

import (
	"hash/maphash"
	"sync"
	"time"

	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/Eyevinn/moqtransport"
	"github.com/prometheus/client_golang/prometheus"
)

// The label values of mlmpub_requests_rejected_total.
const (
	requestSubscribe        = "subscribe"
	requestFetch            = "fetch"
	requestFill             = "fill"
	requestPublishNamespace = "publish_namespace"

	reasonUnknownNamespace = "unknown_namespace"
	reasonUnknownTrack     = "unknown_track"
	reasonNoCatalog        = "no_catalog"
	reasonNotCatalog       = "not_catalog"
	reasonInvalidRange     = "invalid_range"
	reasonNotAccepted      = "not_accepted"
)

const (
	catalogTrackName = "catalog"

	packagingCMAF   = "cmaf"
	packagingLOCMAF = "locmaf"
	packagingLOC    = "loc"
	packagingMoqMI  = "moqmi"

	mediaVideo     = "video"
	mediaAudio     = "audio"
	mediaSubtitles = "subtitles"

	// interopTrackLabel is the track label of all subscriptions to the interop
	// namespace, whose track names the client chooses.
	interopTrackLabel = "any"

	// maxDailyClientEntries limits the memory of dailyClients, about 20 bytes
	// per entry.
	maxDailyClientEntries = 500_000
)

// rejections are the request types and reasons that mlmpub can reject with.
var rejections = map[string][]string{
	requestSubscribe:        {reasonUnknownNamespace, reasonUnknownTrack, reasonNoCatalog},
	requestFetch:            {reasonUnknownNamespace, reasonNoCatalog, reasonNotCatalog, reasonInvalidRange},
	requestFill:             {reasonUnknownNamespace, reasonNoCatalog, reasonNotCatalog, reasonInvalidRange},
	requestPublishNamespace: {reasonNotAccepted},
}

// Metrics are the Prometheus metrics of a Handler. They may be public, so they
// only have totals, and labels from sets that a client cannot extend.
//
// A nil *Metrics is valid and counts nothing.
type Metrics struct {
	sessionsActive *prometheus.GaugeVec
	sessions       *prometheus.CounterVec
	subsActive     *prometheus.GaugeVec
	subs           *prometheus.CounterVec
	rejected       *prometheus.CounterVec
	objects        *prometheus.CounterVec
	bytes          *prometheus.CounterVec
	clients        *dailyClients
}

// NewMetrics returns the metrics of a Handler that serves namespaces,
// registered in reg.
func NewMetrics(reg prometheus.Registerer, namespaces []NamespaceEntry) *Metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
	}
	m := &Metrics{
		sessionsActive: gauge("mlmpub_sessions_active",
			"Number of MoQ sessions now.", "version", "transport"),
		sessions: counter("mlmpub_sessions_total",
			"Number of MoQ sessions established.", "version", "transport"),
		subsActive: gauge("mlmpub_subscriptions_active",
			"Number of subscriptions now to media and subtitle tracks.", "namespace", "track"),
		subs: counter("mlmpub_subscriptions_total",
			"Number of subscriptions accepted.", "namespace", "track"),
		rejected: counter("mlmpub_requests_rejected_total",
			"Number of requests rejected.", "type", "reason"),
		objects: counter("mlmpub_objects_sent_total",
			"Number of media and subtitle objects sent.", "packaging", "media"),
		bytes: counter("mlmpub_bytes_sent_total",
			"Payload bytes of the media and subtitle objects sent.", "packaging", "media"),
		clients: newDailyClients(),
	}
	reg.MustRegister(m.sessionsActive, m.sessions, m.subsActive, m.subs, m.rejected, m.objects, m.bytes, m.clients)
	m.startAtZero(namespaces)
	return m
}

// startAtZero creates the time series with known labels, so that increase()
// includes the first event of each.
func (m *Metrics) startAtZero(namespaces []NamespaceEntry) {
	for _, version := range moqtransport.SupportedALPNs() {
		for _, protocol := range []moqtransport.Protocol{moqtransport.ProtocolQUIC, moqtransport.ProtocolWebTransport} {
			m.sessionsActive.WithLabelValues(version, transportLabel(protocol))
			m.sessions.WithLabelValues(version, transportLabel(protocol))
		}
	}
	for reqType, reasons := range rejections {
		for _, reason := range reasons {
			m.rejected.WithLabelValues(reqType, reason)
		}
	}
	for _, ns := range namespaces {
		namespace := internal.NamespaceString(ns.Namespace)
		for track := range ns.MoqMITracks {
			m.subs.WithLabelValues(namespace, track)
		}
		if ns.Catalog == nil {
			continue
		}
		m.subs.WithLabelValues(namespace, catalogTrackName)
		for _, track := range ns.Catalog.Tracks {
			m.subs.WithLabelValues(namespace, track.Name)
		}
	}
}

func transportLabel(p moqtransport.Protocol) string {
	if p == moqtransport.ProtocolWebTransport {
		return "webtransport"
	}
	return "quic"
}

// sessionStarted counts an established session, and returns the function to
// call when it ends.
func (m *Metrics) sessionStarted(version moqtransport.Version, protocol moqtransport.Protocol) (ended func()) {
	if m == nil {
		return func() {}
	}
	labels := []string{version.String(), transportLabel(protocol)}
	m.sessions.WithLabelValues(labels...).Inc()
	active := m.sessionsActive.WithLabelValues(labels...)
	active.Inc()
	return active.Dec
}

// subscribed counts an accepted subscription.
func (m *Metrics) subscribed(namespace []string, track string) {
	if m == nil {
		return
	}
	m.subs.WithLabelValues(internal.NamespaceString(namespace), track).Inc()
}

// reject counts a rejected request.
func (m *Metrics) reject(reqType, reason string) {
	if m == nil {
		return
	}
	m.rejected.WithLabelValues(reqType, reason).Inc()
}

// publication describes a subscription to a media or subtitle track.
type publication struct {
	clientIP  string
	namespace *NamespaceEntry
	track     string
	packaging string
	media     string
}

// publish calls publishTrack with a Publisher for subscription, and counts
// the subscription, its client, and what is sent. It returns when
// publishTrack does.
func (m *Metrics) publish(subscription *moqtransport.Subscription, p publication, publishTrack func(*Publisher)) {
	publisher := &Publisher{subscription: subscription}
	if m == nil {
		publishTrack(publisher)
		return
	}
	m.subscribed(p.namespace.Namespace, p.track)
	if p.clientIP != "" {
		m.clients.add(p.clientIP, feature{p.packaging, protectionLabel(p.namespace.Protection)})
	}
	active := m.subsActive.WithLabelValues(internal.NamespaceString(p.namespace.Namespace), p.track)
	active.Inc()
	defer active.Dec()
	publisher.objects = m.objects.WithLabelValues(p.packaging, p.media)
	publisher.bytes = m.bytes.WithLabelValues(p.packaging, p.media)
	publishTrack(publisher)
}

func protectionLabel(p internal.ProtectionType) string {
	switch p {
	case internal.ProtectionDRM:
		return "drm"
	case internal.ProtectionECCP:
		return "eccp"
	default:
		return "none"
	}
}

// Publisher is where a track is published: a subscription, with counters for
// what is sent to it.
type Publisher struct {
	subscription   *moqtransport.Subscription
	objects, bytes prometheus.Counter // nil if there are no metrics
}

// OpenSubgroup opens a subgroup of the subscription.
func (p *Publisher) OpenSubgroup(groupID, subgroupID uint64, priority uint8,
	opts ...moqtransport.SubgroupOption) (*Subgroup, error) {
	sg, err := p.subscription.OpenSubgroup(groupID, subgroupID, priority, opts...)
	if err != nil {
		return nil, err
	}
	return &Subgroup{Subgroup: sg, publisher: p}, nil
}

// Subgroup is a moqtransport.Subgroup that counts the objects written to it.
type Subgroup struct {
	*moqtransport.Subgroup
	publisher *Publisher
}

// WriteObject writes an object without properties.
func (s *Subgroup) WriteObject(objectID uint64, payload []byte) (int, error) {
	return s.WriteObjectWithProperties(objectID, nil, payload)
}

// WriteObjectWithProperties writes an object with properties.
func (s *Subgroup) WriteObjectWithProperties(objectID uint64, properties moqtransport.KVPList,
	payload []byte) (int, error) {
	n, err := s.Subgroup.WriteObjectWithProperties(objectID, properties, payload)
	if err == nil && s.publisher.objects != nil {
		s.publisher.objects.Inc()
		s.publisher.bytes.Add(float64(n))
	}
	return n, err
}

// feature is what clients are counted by.
type feature struct {
	packaging, protection string
}

// dailyClients counts the client addresses that have got a media or subtitle
// track since midnight UTC, in total and by feature. It is a
// prometheus.Collector, so that the counts are 0 from midnight and not from
// the first subscription after it.
//
// It does not keep the addresses, only hashes with a seed that is random for
// each day.
type dailyClients struct {
	mu          sync.Mutex
	now         func() time.Time
	maxEntries  int
	allDesc     *prometheus.Desc
	featureDesc *prometheus.Desc

	day       time.Time
	seed      maphash.Seed
	entries   int
	all       map[uint64]struct{}
	byFeature map[feature]map[uint64]struct{}
}

func newDailyClients() *dailyClients {
	return &dailyClients{
		now:        time.Now,
		maxEntries: maxDailyClientEntries,
		allDesc: prometheus.NewDesc("mlmpub_clients_today",
			"Number of client addresses that have got a media or subtitle track since midnight UTC.", nil, nil),
		featureDesc: prometheus.NewDesc("mlmpub_feature_clients_today",
			"Number of client addresses that have got a track with a packaging and protection since midnight UTC.",
			[]string{"packaging", "protection"}, nil),
	}
}

// add counts the client at address ip, for f and in total.
func (d *dailyClients) add(ip string, f feature) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.startDay()
	client := maphash.String(d.seed, ip)
	d.addTo(d.all, client)
	clients, ok := d.byFeature[f]
	if !ok {
		clients = make(map[uint64]struct{})
		d.byFeature[f] = clients
	}
	d.addTo(clients, client)
}

// addTo adds client to clients, unless the limit is reached. The caller must
// hold mu.
func (d *dailyClients) addTo(clients map[uint64]struct{}, client uint64) {
	if _, ok := clients[client]; ok || d.entries >= d.maxEntries {
		return
	}
	clients[client] = struct{}{}
	d.entries++
}

// startDay forgets all clients if a new day has started. The caller must hold
// mu.
func (d *dailyClients) startDay() {
	today := d.now().UTC().Truncate(24 * time.Hour)
	if d.all != nil && today.Equal(d.day) {
		return
	}
	d.day = today
	d.seed = maphash.MakeSeed()
	d.entries = 0
	d.all = make(map[uint64]struct{})
	d.byFeature = make(map[feature]map[uint64]struct{})
}

// Describe implements prometheus.Collector.
func (d *dailyClients) Describe(ch chan<- *prometheus.Desc) {
	ch <- d.allDesc
	ch <- d.featureDesc
}

// Collect implements prometheus.Collector.
func (d *dailyClients) Collect(ch chan<- prometheus.Metric) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.startDay()
	ch <- prometheus.MustNewConstMetric(d.allDesc, prometheus.GaugeValue, float64(len(d.all)))
	for f, clients := range d.byFeature {
		ch <- prometheus.MustNewConstMetric(d.featureDesc, prometheus.GaugeValue, float64(len(clients)),
			f.packaging, f.protection)
	}
}
