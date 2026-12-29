package pub

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eyevinn/moqtransport"
	"github.com/stretchr/testify/require"

	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/Eyevinn/moqlivemock/internal/testconn"
)

// TestEndOfGroupSignal: every media publisher sets the END_OF_GROUP bit and
// FINs a complete group, and resets the subgroup when it stops in mid-group,
// since a FIN would then say that the missing objects do not exist.
func TestEndOfGroupSignal(t *testing.T) {
	asset, err := internal.LoadAsset("../../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NoError(t, asset.AddSubtitleTracks([]string{"en"}, nil))
	require.NotEmpty(t, asset.SubtitleTracks)
	st := asset.SubtitleTracks[0]
	const video = "video_400kbps_avc"
	const audio = "audio_monotonic_128kbps_aac"

	cases := []struct {
		name    string
		publish func(ctx context.Context, s *moqtransport.Subscription)
		// singleObject groups are complete as soon as they start, so there
		// is no mid-group to stop in.
		singleObject bool
	}{
		{name: "cmaf", publish: func(ctx context.Context, s *moqtransport.Subscription) {
			PublishTrack(ctx, &Publisher{subscription: s}, asset, video, "cmaf")
		}},
		{name: "loc", publish: func(ctx context.Context, s *moqtransport.Subscription) {
			PublishLOCTrack(ctx, &Publisher{subscription: s}, asset, video)
		}},
		{name: "moq-mi video", publish: func(ctx context.Context, s *moqtransport.Subscription) {
			PublishMoqMITrack(ctx, &Publisher{subscription: s}, asset, video, "video0")
		}},
		{name: "moq-mi audio", singleObject: true, publish: func(ctx context.Context, s *moqtransport.Subscription) {
			PublishMoqMITrack(ctx, &Publisher{subscription: s}, asset, audio, "audio0")
		}},
		{name: "subtitle", singleObject: true, publish: func(ctx context.Context, s *moqtransport.Subscription) {
			PublishSubtitleTrack(ctx, &Publisher{subscription: s}, st, st.Name, "cmaf")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				server := &moqtransport.Session{
					SubscribeHandler: moqtransport.SubscribeHandlerFunc(func(r *moqtransport.SubscribeRequest) {
						s, err := r.Accept()
						if err != nil {
							return
						}
						tc.publish(ctx, s)
					}),
				}
				client := &moqtransport.Session{SubgroupEndEvents: true}
				sConn, cConn := testconn.Pair()
				go func() { _ = server.Run(t.Context(), sConn) }()
				require.NoError(t, client.Run(t.Context(), cConn))
				remote, err := client.Subscribe(t.Context(), []string{"test"}, "track")
				require.NoError(t, err)

				// A complete group: objects with the bit, then a FIN.
				nrObjects := 0
				for {
					obj, err := remote.ReadObject(t.Context())
					require.NoError(t, err)
					require.True(t, obj.EndOfGroup)
					require.False(t, obj.SubgroupReset)
					if obj.EndsSubgroup {
						break
					}
					nrObjects++
				}
				require.Positive(t, nrObjects)

				if !tc.singleObject {
					// The next group, stopped after its first object.
					obj, err := remote.ReadObject(t.Context())
					require.NoError(t, err)
					require.Zero(t, obj.ObjectID)
					cancel()
					for !obj.SubgroupReset {
						require.False(t, obj.EndsSubgroup, "a truncated group must not end with a FIN")
						obj, err = remote.ReadObject(t.Context())
						require.NoError(t, err)
					}
				}

				cancel()
				_ = sConn.CloseWithError(0, "")
				_ = cConn.CloseWithError(0, "")
				time.Sleep(2 * time.Second)
			})
		})
	}
}
