// BEGIN OPENVIDU BLOCK
package sfu

// Holding the media of a DownTrack until the client has the answer that brings
// it (see pkg/rtc/openvidu_hold_media.go for who needs it and why).

// OpenViduHoldMedia keeps the DownTrack from sending, once bound and connected,
// until OpenViduReleaseMedia. It holds only a DownTrack that is not bound yet,
// and returns whether it is held.
func (d *DownTrack) OpenViduHoldMedia() bool {
	d.bindLock.Lock()
	defer d.bindLock.Unlock()
	if d.isClosed.Load() || d.bindState.Load() != bindStateUnbound {
		return false
	}
	d.mediaHeld.Store(true)
	return true
}

// OpenViduReleaseMedia lets the DownTrack send, as soon as it is bound and
// connected.
func (d *DownTrack) OpenViduReleaseMedia() {
	d.bindLock.Lock()
	defer d.bindLock.Unlock()
	if d.mediaHeld.Swap(false) && !d.isClosed.Load() {
		d.onBindAndConnectedChange()
	}
}

// END OPENVIDU BLOCK
