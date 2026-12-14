// BEGIN OPENVIDU BLOCK
package rtc

import (
	"github.com/livekit/protocol/codecs/mime"
	"github.com/livekit/protocol/livekit"

	"github.com/livekit/livekit-server/pkg/sfu/buffer"
)

// A new video track gives the layers of every codec their spatial layer, as UpdateCodecRids does once a codec is
// published.
//
// LiveKit sets them only from the offer that publishes a codec, so until then the layers of a backup codec, which
// are those of the track (req.Layers), are all on spatial layer 0. A subscriber that needs the backup asks for HIGH
// (SubscribedTrack.OnCodecNegotiated): GetSpatialLayerForVideoQuality maps it to the spatial layer of the highest
// layer the codec has, and GetVideoQualityForSpatialLayer turns that spatial layer back into the quality of the first
// layer on it. With two layers (LOW and MEDIUM, as livekit-client sends a VP9 or AV1 screen share in simulcast), HIGH
// gives spatial layer 1, which no layer has, so the subscriber asked for quality OFF: the publisher was never asked
// for the backup, and the subscription stayed without media ("track not bound after timeout"). With three layers,
// HIGH gave spatial layer 0, so LOW.

// openviduSetCodecSpatialLayers gives each layer of every codec of ti the spatial layer of its quality among the
// layers of that codec. The offer that publishes a codec sets the same ones again.
func openviduSetCodecSpatialLayers(ti *livekit.TrackInfo) {
	if ti.Type != livekit.TrackType_VIDEO {
		return
	}

	for _, codec := range ti.Codecs {
		mimeType := mime.NormalizeMimeType(codec.MimeType)
		for _, layer := range codec.Layers {
			layer.SpatialLayer = buffer.VideoQualityToSpatialLayer(mimeType, layer.Quality, ti)
		}
	}
}

// END OPENVIDU BLOCK
