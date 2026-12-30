package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type SMSReplyTarget struct {
	Address  string `json:"address"`
	SubID    int    `json:"sub_id"`
	SimLabel string `json:"sim_label"`
	SentAt   int64  `json:"sent_at"`
}

type State struct {
	LastSMSID       int64                    `json:"last_sms_id"`
	LastRCSID       int64                    `json:"last_rcs_id"`
	RCSBaselineDone bool                     `json:"rcs_baseline_done"`
	LastUpdateID    int64                    `json:"last_update_id"`
	HasSeenPD       bool                     `json:"has_seen_pd"`
	BypassMode         string                   `json:"bypass_mode,omitempty"`          // "", "auto", "force_bypass", "force_charge"
	PreferredRadioMode string                   `json:"preferred_radio_mode,omitempty"` // "", "4g", "5g4g", "5g"
	AnchorLat          float64                  `json:"anchor_lat,omitempty"`
	AnchorLon          float64                  `json:"anchor_lon,omitempty"`
	ReplyMap           map[int64]SMSReplyTarget `json:"reply_map,omitempty"`
	RecentSMSFPs       map[string]int64         `json:"recent_sms_fps,omitempty"`
}

const (
	maxReplyMapEntries = 200
	maxSMSFPEntries    = 200
)

func (s *State) IsDuplicateSMS(fp string, nowUnix, ttlSec int64) bool {
	if fp == "" || s.RecentSMSFPs == nil {
		return false
	}
	ts, ok := s.RecentSMSFPs[fp]
	if !ok {
		return false
	}
	if ttlSec <= 0 {
		return true
	}
	return nowUnix-ts <= ttlSec
}

func (s *State) MarkSMSFingerprint(fp string, nowUnix int64) {
	if fp == "" {
		return
	}
	if s.RecentSMSFPs == nil {
		s.RecentSMSFPs = make(map[string]int64)
	}
	s.RecentSMSFPs[fp] = nowUnix
	for len(s.RecentSMSFPs) > maxSMSFPEntries {
		var oldestKey string
		var oldestTS int64 = 1<<63 - 1
		for k, ts := range s.RecentSMSFPs {
			if ts < oldestTS || (ts == oldestTS && k < oldestKey) {
				oldestTS = ts
				oldestKey = k
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.RecentSMSFPs, oldestKey)
	}
}

func (s *State) PutReplyTarget(msgID int64, target SMSReplyTarget) {
	if msgID <= 0 || target.Address == "" {
		return
	}
	if s.ReplyMap == nil {
		s.ReplyMap = make(map[int64]SMSReplyTarget)
	}
	s.ReplyMap[msgID] = target
	for len(s.ReplyMap) > maxReplyMapEntries {
		var oldestID int64
		var oldestTS int64 = 1<<63 - 1
		for id, v := range s.ReplyMap {
			if v.SentAt < oldestTS || (v.SentAt == oldestTS && id < oldestID) {
				oldestTS = v.SentAt
				oldestID = id
			}
		}
		if oldestID == 0 {
			break
		}
		delete(s.ReplyMap, oldestID)
	}
}

type StateStore struct {
	mu   sync.Mutex
	path string
	data State
}

func NewStateStore(path string) *StateStore {
	s := &StateStore{path: path}
	raw, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(raw, &s.data)
	}
	return s
}

func (s *StateStore) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data
}

func (s *StateStore) Update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.data)
	return s.saveLocked()
}

func (s *StateStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.path)
}
