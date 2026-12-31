// BEGIN OPENVIDU BLOCK

package service

import (
	"hash/maphash"
	"sync"

	"github.com/livekit/protocol/livekit"
)

// participantStoreLocks has the store writes of a participant done one at a time, each with the state that the participant
// has at that moment.
//
// LiveKit stores a participant after each of its changes, from the goroutine of that change. When two changes come together,
// such as an audio and a video track of the same offer, the older state could reach the store last and stay there until the
// next change: ListParticipants and GetParticipant answered without the second track, though it was published and everyone
// received it. In the same way, a write that comes after the participant is deleted would leave it there until the room ends.
type participantStoreLocks struct {
	// Participants share the locks, so that there is none to delete. Two of them rarely have the same one.
	locks [256]sync.Mutex
}

var participantStoreSeed = maphash.MakeSeed()

// lock waits for the write in progress of the participant, if there is one, and returns what ends the caller's.
func (l *participantStoreLocks) lock(room livekit.RoomName, identity livekit.ParticipantIdentity) (unlock func()) {
	lock := &l.locks[maphash.Comparable(participantStoreSeed, [2]string{string(room), string(identity)})%uint64(len(l.locks))]
	lock.Lock()
	return lock.Unlock
}

// END OPENVIDU BLOCK
