package rtc

import (
	"sync"
	"time"

	"github.com/kulikov0/headless-client/webrtc"
)

const dcFlowRecheckInterval = 100 * time.Millisecond

type DCFlowGate struct {
	channel   *webrtc.DataChannel
	highWater uint64
	lowWater  uint64
	mutex     sync.Mutex
	lowSignal chan struct{}
}

func NewDCFlowGate(channel *webrtc.DataChannel, maximumBufferedAmount uint64) *DCFlowGate {
	gate := &DCFlowGate{
		channel:   channel,
		highWater: maximumBufferedAmount,
		lowWater:  maximumBufferedAmount / 2,
		lowSignal: make(chan struct{}, 1),
	}
	channel.SetBufferedAmountLowThreshold(gate.lowWater)
	channel.OnBufferedAmountLow(func() {
		select {
		case gate.lowSignal <- struct{}{}:
		default:
		}
	})
	return gate
}

func (g *DCFlowGate) Acquire() {
	g.mutex.Lock()
	if g.channel.BufferedAmount() <= g.highWater {
		return
	}
	for g.channel.BufferedAmount() > g.lowWater && g.channel.ReadyState() == webrtc.DataChannelStateOpen {
		select {
		case <-g.lowSignal:
		case <-time.After(dcFlowRecheckInterval):
		}
	}
}

func (g *DCFlowGate) Release() {
	g.mutex.Unlock()
}
