package relay_test

import (
	"context"
	"io"
	"testing"
	"testing/synctest"

	"github.com/Eyevinn/moqlivemock/internal/relay"
	"github.com/Eyevinn/moqlivemock/internal/testconn"
	"github.com/Eyevinn/moqtransport"
	"github.com/stretchr/testify/require"
)

// malformedObject carries a Mandatory Track Property, which no Object may
// have, so receiving it makes the track malformed.
var malformedObject = moqtransport.Object{
	GroupID: 1, ObjectID: 0, Priority: 128, Payload: []byte("bad"),
	Properties: moqtransport.KVPList{{Type: 0x4000, ValueVarInt: 1}},
}

// resetRecorder is a relay-side connection that reports the codes the relay
// resets its unidirectional streams with, which testconn does not carry over.
type resetRecorder struct {
	*testconn.Conn
	codes chan moqtransport.StreamErrorCode
}

func (c *resetRecorder) OpenUniStream() (moqtransport.SendStream, error) {
	return c.OpenUniStreamSync(context.Background())
}

func (c *resetRecorder) OpenUniStreamSync(ctx context.Context) (moqtransport.SendStream, error) {
	s, err := c.Conn.OpenUniStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return &recordedStream{SendStream: s, codes: c.codes}, nil
}

type recordedStream struct {
	moqtransport.SendStream
	codes chan moqtransport.StreamErrorCode
}

func (s *recordedStream) Reset(code uint32) {
	s.codes <- moqtransport.StreamErrorCode(code)
	s.SendStream.Reset(code)
}

// malformedFetchPublisher is a publisher whose FETCH responses make their
// track malformed.
func malformedFetchPublisher() *fanoutPublisher {
	pub := newFanoutPublisher()
	pub.session.FetchHandler = moqtransport.FetchHandlerFunc(func(r *moqtransport.FetchRequest) {
		response, err := r.Accept()
		if err != nil {
			return
		}
		// Let the relay see FETCH_OK and answer downstream first.
		synctest.Wait()
		_ = response.WriteObject(malformedObject)
	})
	return pub
}

// relayWithRecorder connects pub, which announces testNamespace, and a bare subscriber to a relay
// over the draft alpn names, recording the relay's resets toward the
// subscriber.
func relayWithRecorder(t *testing.T, alpn string, pub *moqtransport.Session) (*moqtransport.Session,
	chan moqtransport.StreamErrorCode) {
	t.Helper()
	h := relay.NewHandler(io.Discard)
	psConn, pcConn := testconn.PairALPN(alpn)
	go h.Handle(t.Context(), psConn)
	require.NoError(t, pub.Run(t.Context(), pcConn))
	_, err := pub.PublishNamespace(t.Context(), testNamespace)
	require.NoError(t, err)

	ssConn, scConn := testconn.PairALPN(alpn)
	codes := make(chan moqtransport.StreamErrorCode, 16)
	go h.Handle(t.Context(), &resetRecorder{Conn: ssConn, codes: codes})
	sub := &moqtransport.Session{Implementation: "mlmrel-test-client"}
	require.NoError(t, sub.Run(t.Context(), scConn))
	t.Cleanup(func() { shutdown(psConn, pcConn, ssConn, scConn) })
	return sub, codes
}

func forEachDraft(t *testing.T, test func(t *testing.T, alpn string)) {
	for _, alpn := range moqtransport.SupportedALPNs() {
		t.Run(alpn, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { test(t, alpn) })
		})
	}
}

// TestMalformedTrackEndsSubscription: when the upstream track turns out to be
// malformed, every downstream subscriber gets PUBLISH_DONE MALFORMED_TRACK
// after the objects before it, never the malformed object, and the track can
// be subscribed to afresh.
func TestMalformedTrackEndsSubscription(t *testing.T) {
	forEachDraft(t, func(t *testing.T, alpn string) {
		pub := newFanoutPublisher()
		sub, _ := relayWithRecorder(t, alpn, pub.session)

		var remotes []*moqtransport.RemoteTrack
		for range 2 {
			remote, err := sub.Subscribe(t.Context(), testNamespace, "test-track")
			require.NoError(t, err)
			remotes = append(remotes, remote)
		}
		upSub := <-pub.subs

		good, err := upSub.OpenSubgroup(0, 0, 128)
		require.NoError(t, err)
		_, err = good.WriteObject(0, []byte("good"))
		require.NoError(t, err)
		require.NoError(t, good.Close())
		synctest.Wait()
		bad, err := upSub.OpenSubgroup(1, 0, 128, moqtransport.WithObjectProperties())
		require.NoError(t, err)
		_, err = bad.WriteObjectWithProperties(0, malformedObject.Properties, malformedObject.Payload)
		require.NoError(t, err)

		for _, remote := range remotes {
			obj, err := remote.ReadObject(t.Context())
			require.NoError(t, err)
			require.Equal(t, []byte("good"), obj.Payload)
			_, err = remote.ReadObject(t.Context())
			require.Error(t, err)
			done, ok := remote.PublishDone()
			require.True(t, ok)
			require.Equal(t, moqtransport.PublishDoneMalformedTrack, done.Code)
		}

		_, err = sub.Subscribe(t.Context(), testNamespace, "test-track")
		require.NoError(t, err)
		require.Equal(t, int32(2), pub.accepts.Load(), "a new upstream subscription")
	})
}

// TestMalformedTrackResetsFetch: a proxied FETCH whose upstream response makes
// the track malformed is reset with MALFORMED_TRACK.
func TestMalformedTrackResetsFetch(t *testing.T) {
	forEachDraft(t, func(t *testing.T, alpn string) {
		sub, codes := relayWithRecorder(t, alpn, malformedFetchPublisher().session)

		_, err := sub.Fetch(t.Context(), testNamespace, "test-track",
			moqtransport.AbsoluteRange(moqtransport.Location{Group: 1}, moqtransport.Location{Group: 1}))
		require.NoError(t, err)
		require.Equal(t, moqtransport.StreamErrorMalformedTrack, <-codes)
	})
}

// TestMalformedTrackRejectsFetch: a FETCH the upstream has not answered when
// another one shows the track to be malformed is refused with MALFORMED_TRACK.
func TestMalformedTrackRejectsFetch(t *testing.T) {
	forEachDraft(t, func(t *testing.T, alpn string) {
		pub := newFanoutPublisher()
		pub.session.FetchHandler = moqtransport.FetchHandlerFunc(func(r *moqtransport.FetchRequest) {
			if end, _ := r.Filter().End(); end.Group == 0 {
				<-r.Context().Done() // never answers
				return
			}
			if response, err := r.Accept(); err == nil {
				_ = response.WriteObject(malformedObject)
			}
		})
		sub, _ := relayWithRecorder(t, alpn, pub.session)

		unanswered := make(chan error, 1)
		go func() {
			_, err := sub.Fetch(t.Context(), testNamespace, "test-track",
				moqtransport.AbsoluteRange(moqtransport.Location{}, moqtransport.Location{}))
			unanswered <- err
		}()
		synctest.Wait()
		_, _ = sub.Fetch(t.Context(), testNamespace, "test-track",
			moqtransport.AbsoluteRange(moqtransport.Location{Group: 1}, moqtransport.Location{Group: 1}))
		requireRequestError(t, <-unanswered, moqtransport.RequestErrorMalformedTrack)
	})
}

// TestMalformedTrackResetsFill: a fill the relay fetches upstream is reset with
// MALFORMED_TRACK when it makes the track malformed, and the subscriptions to
// the track end with the same code.
func TestMalformedTrackResetsFill(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pub := malformedFetchPublisher()
		sub, codes := relayWithRecorder(t, moqtransport.SupportedALPNs()[0], pub.session)
		require.Equal(t, moqtransport.Version22, sub.Version())

		first, err := sub.Subscribe(t.Context(), testNamespace, "test-track")
		require.NoError(t, err)
		sg, err := (<-pub.subs).OpenSubgroup(5, 0, 128)
		require.NoError(t, err)
		_, err = sg.WriteObject(0, []byte("live"))
		require.NoError(t, err)
		_, err = first.ReadObject(t.Context())
		require.NoError(t, err)

		// Group 1 was never cached, so the fill goes upstream.
		filled, err := sub.Subscribe(t.Context(), testNamespace, "test-track",
			moqtransport.WithFilter(moqtransport.NextObject()),
			moqtransport.WithFill(moqtransport.FillRange(moqtransport.AbsoluteStart(moqtransport.Location{Group: 1}))))
		require.NoError(t, err)
		_, err = filled.Fill().ReadObject(t.Context())
		require.Error(t, err)
		require.NotErrorIs(t, err, moqtransport.ErrFetchComplete)

		// The fill and the still open live subgroup of each subscription are
		// reset, in any order.
		synctest.Wait()
		require.Len(t, codes, 3)
		for range 3 {
			require.Equal(t, moqtransport.StreamErrorMalformedTrack, <-codes)
		}
		done, ok := first.PublishDone()
		require.True(t, ok)
		require.Equal(t, moqtransport.PublishDoneMalformedTrack, done.Code)
	})
}

// TestUpstreamFetchReset: a proxied FETCH the publisher resets part-way is
// reset downstream too, not closed as if it were complete.
func TestUpstreamFetchReset(t *testing.T) {
	forEachDraft(t, func(t *testing.T, alpn string) {
		pub := newFanoutPublisher()
		pub.session.FetchHandler = moqtransport.FetchHandlerFunc(func(r *moqtransport.FetchRequest) {
			response, err := r.Accept()
			if err != nil {
				return
			}
			_ = response.WriteObject(moqtransport.Object{GroupID: 1, Priority: 128, Payload: []byte("first")})
			synctest.Wait()
			response.Reset(moqtransport.StreamErrorInternal)
		})
		sub, codes := relayWithRecorder(t, alpn, pub.session)

		fs, err := sub.Fetch(t.Context(), testNamespace, "test-track",
			moqtransport.AbsoluteRange(moqtransport.Location{Group: 1}, moqtransport.Location{Group: 5}))
		require.NoError(t, err)
		fo, err := fs.ReadObject(t.Context())
		require.NoError(t, err)
		require.Equal(t, []byte("first"), fo.Payload)
		_, err = fs.ReadObject(t.Context())
		require.Error(t, err)
		require.NotErrorIs(t, err, moqtransport.ErrFetchComplete)
		require.Equal(t, moqtransport.StreamErrorInternal, <-codes)
	})
}
