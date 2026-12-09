package pipeline

import (
	"fmt"
	"time"
	"weak"

	"github.com/go-gst/go-gst/gst"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/apperror"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/bfcpserver"
	"github.com/livekit/sip/pkg/sip/pipeline/elements/sipcompositor"
)

const latencyStuckAfter = 10 * time.Second

func (p *Pipeline) SetupBus() {
	if p.bus != nil {
		p.pipeline.Log(CAT, gst.LevelError, "Bus already set up")
		return
	}

	p.bus = p.Pipeline().GetPipelineBus()
	p.pipeline.Log(CAT, gst.LevelDebug, "Setting bus to non-flushing")
	p.bus.SetFlushing(false)

	p.DumpDotLoop()

	pweak := weak.Make(p)
	if !p.bus.AddWatch(func(msg *gst.Message) bool {
		p := pweak.Value()
		if p == nil {
			fmt.Printf("Pipeline has been garbage collected, stopping bus watch\n")
			return false
		}
		success := p.onMessage(msg)
		return success
	}) {
		p.pipeline.Log(CAT, gst.LevelError, "Failed to add bus watch")
	}
}

func (p *Pipeline) CloseBus() {
	if p.bus == nil {
		p.pipeline.Log(CAT, gst.LevelWarning, "Bus not set up, cannot close")
		return
	}
	p.bus.SetFlushing(true)
	p.bus.RemoveWatch()
	p.bus = nil
}

func (p *Pipeline) onMessage(msg *gst.Message) bool {
	if p.Closed() {
		return true
	}
	pipeline := p.pipeline
	if pipeline == nil {
		return true
	}
	switch msg.Type() {
	case gst.MessageError:
		gErr := msg.ParseError()
		pipeline.Log(CAT, gst.LevelError, fmt.Sprintf("Pipeline error\nerr=%v\ndebug=%s", gErr, gErr.DebugString()))
		select {
		case p.dumpCH <- true:
		default:
		}
		if gErr.Domain() == apperror.AppErrorDomain.ToDomainQuark() && gErr.Code() == apperror.AppFatalError {
			go func() {
				// Leave the dump loop a moment to capture the failing graph before teardown.
				time.Sleep(500 * time.Millisecond)
				p.Close()
			}()
		}
	case gst.MessageLatency:
		pipeline.Log(CAT, gst.LevelDebug, "Pipeline latency changed")
		p.latencyRun.trigger(func() { p.recalculateLatency(pipeline) })
	case gst.MessageElement:
		structure := msg.GetStructure()
		if structure == nil {
			pipeline.Log(CAT, gst.LevelWarning, "Received element message with no structure")
			return true
		}
		switch name := structure.Name(); name {
		case "level":
			// Ignore level messages to avoid log spam
			return true
		case "dtmf-event":
			nbVal, err := structure.GetValue("number")
			if err != nil || nbVal == nil {
				pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Received dtmf-event message with no number field\nnbVal=%v\nerr=%v", nbVal, err))
				return true
			}
			nb, ok := nbVal.(int)
			if !ok {
				pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Received dtmf-event message with invalid number field\nnbValType=%T\nnbVal=%v", nbVal, nbVal))
				return true
			}
			seq := p.dtmfSeq.Add(1)
			methodVal, _ := structure.GetValue("method")
			method, _ := methodVal.(int)
			pipeline.Log(CAT, gst.LevelInfo, fmt.Sprintf("Received DTMF event\nseq=%d\nmethod=%d", seq, method))
			// This runs on the GLib main loop: never block it on the reader.
			select {
			case p.dtmfCh <- DTMFEvent{Number: nb, Method: method, At: time.Now()}:
			default:
				pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("DTMF queue full, dropping digit\nseq=%d", seq))
			}
			return true
		case sipcompositor.SelectorSwitchMessage:
			if p.SipIo != nil {
				kind, _ := structure.GetValue("kind")
				branch, _ := structure.GetValue("branch")
				pad, _ := structure.GetValue("pad")
				p.SipIo.log.Infow("Switched input-selector to another branch", "kind", kind, "branch", branch, "pad", pad)
			}
			return true
		case bfcpserver.FloorDecisionMessage:
			if p.SipIo != nil {
				p.SipIo.log.Infow("BFCP floor decision", bfcpserver.FloorDecisionFields(structure)...)
			}
			return true
		default:
			pipeline.Log(CAT, gst.LevelDebug, fmt.Sprintf("Received element message\nname=%s\nstructure=%s", name, structure.String()))
			return true
		}
	case gst.MessageStateChanged:
		select {
		case p.dumpCH <- false:
		default:
		}
	case gst.MessageQoS:
		p.logQoS(msg)
	default:
		pipeline.Log(CAT, gst.LevelTrace, fmt.Sprintf("Unhandled bus message\ntype=%v", msg.Type()))
	}
	return true
}

func (p *Pipeline) recalculateLatency(pipeline *gst.Pipeline) {
	if p.Closed() {
		return
	}
	stuck := time.AfterFunc(latencyStuckAfter, func() {
		CAT.Log(gst.LevelError, fmt.Sprintf("Pipeline latency recalculation still blocked\ncallID=%s\nafter=%s", p.sipCallID, latencyStuckAfter))
	})
	defer stuck.Stop()
	if !pipeline.RecalculateLatency() {
		level := gst.LevelWarning
		if p.latencyWarned.Swap(true) {
			level = gst.LevelDebug
		}
		pipeline.Log(CAT, level, "Failed to recalculate pipeline latency")
	}
}

// logQoS reports buffers dropped by an element that posts QoS messages, at
// most once per second per source; the counters are cumulative.
func (p *Pipeline) logQoS(msg *gst.Message) {
	src := msg.Source()
	now := time.Now()
	p.qosMu.Lock()
	if now.Sub(p.qosLast[src]) < time.Second {
		p.qosMu.Unlock()
		return
	}
	p.qosLast[src] = now
	p.qosMu.Unlock()

	values := msg.ParseQoS()
	processed, dropped := "?", "?"
	if st := msg.GetStructure(); st != nil {
		if v, err := st.GetValue("processed"); err == nil {
			processed = fmt.Sprint(v)
		}
		if v, err := st.GetValue("dropped"); err == nil {
			dropped = fmt.Sprint(v)
		}
	}
	p.pipeline.Log(CAT, gst.LevelWarning, fmt.Sprintf("Buffers dropped\nsource=%s\nlive=%t\nrunning_time=%s\nprocessed=%s\ndropped=%s", src, values.Live, values.RunningTime, processed, dropped))
}

type DTMFEvent struct {
	Number int
	Method int
	At     time.Time
}

func (p *Pipeline) DTMF() chan DTMFEvent {
	return p.dtmfCh
}
