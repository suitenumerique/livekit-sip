// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pipeline

import (
	"math"
	"strings"
	"sync"

	"github.com/go-gst/go-glib/glib"
	"github.com/go-gst/go-gst/gst"

	"github.com/livekit/sip/pkg/sip/pipeline/elements/audiobus"
)

const (
	levelActiveDb = -50.0
	levelFloorDb  = -140.0
)

type AudioLevel struct {
	Seconds       int
	ActiveSeconds int
	MeanDb        float64
	ActiveMeanDb  float64
	PeakDb        float64
}

type levelMeter struct {
	mu           sync.Mutex
	seconds      int
	active       int
	energy       float64
	activeEnergy float64
	peakDb       float64
}

func (m *levelMeter) observe(rmsDb, peakDb float64) {
	if math.IsNaN(rmsDb) || math.IsNaN(peakDb) {
		return
	}
	rmsDb, peakDb = math.Max(rmsDb, levelFloorDb), math.Max(peakDb, levelFloorDb)
	energy := math.Pow(10, rmsDb/10)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seconds == 0 || peakDb > m.peakDb {
		m.peakDb = peakDb
	}
	m.seconds++
	m.energy += energy
	if rmsDb > levelActiveDb {
		m.active++
		m.activeEnergy += energy
	}
}

func (m *levelMeter) snapshot() *AudioLevel {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seconds == 0 {
		return nil
	}
	l := &AudioLevel{
		Seconds:       m.seconds,
		ActiveSeconds: m.active,
		MeanDb:        energyDb(m.energy / float64(m.seconds)),
		ActiveMeanDb:  levelFloorDb,
		PeakDb:        roundDb(m.peakDb),
	}
	if m.active > 0 {
		l.ActiveMeanDb = energyDb(m.activeEnergy / float64(m.active))
	}
	return l
}

func energyDb(energy float64) float64 {
	return roundDb(math.Max(10*math.Log10(energy), levelFloorDb))
}

func roundDb(db float64) float64 {
	return math.Round(db*10) / 10
}

type audioLevels struct {
	fromDevice levelMeter
	toDevice   levelMeter
}

func (a *audioLevels) meter(source string) *levelMeter {
	switch {
	case strings.HasPrefix(source, audiobus.LevelFromDevice):
		return &a.fromDevice
	case strings.HasPrefix(source, audiobus.LevelToDevice):
		return &a.toDevice
	}
	return nil
}

func (a *audioLevels) observe(source string, structure *gst.Structure) {
	m := a.meter(source)
	if m == nil {
		return
	}
	rms, ok := maxChannelDb(structure, "rms")
	if !ok {
		return
	}
	peak, ok := maxChannelDb(structure, "peak")
	if !ok {
		return
	}
	m.observe(rms, peak)
}

func maxChannelDb(structure *gst.Structure, field string) (float64, bool) {
	v, err := structure.GetValue(field)
	if err != nil {
		return 0, false
	}
	arr, ok := v.(*glib.ValueArray)
	if !ok || arr == nil {
		return 0, false
	}
	values, err := arr.Values()
	if err != nil || len(values) == 0 {
		return 0, false
	}
	best := math.Inf(-1)
	for _, v := range values {
		db, ok := v.(float64)
		if !ok {
			return 0, false
		}
		best = math.Max(best, db)
	}
	return best, true
}
