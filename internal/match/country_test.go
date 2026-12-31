package match

import "testing"

func TestOutsideUS(t *testing.T) {
	tests := []struct {
		location string
		want     bool
	}{
		{"Remote - Canada", true},
		{"Remote Poland", true},
		{"Tokyo, Japan", true},
		{"UK - London", true},
		{"São Paulo", true},
		{"EMEA - Remote", true},
		{"Mohali, IND; Remote - India", true},
		{"Remote Ireland; Remote, France; Remote, United Kingdom", true},
		{"Canada - Remote (ON, AB, BC, or NS Only)", true},

		{"Remote, Canada; Remote, United States", false},
		{"US, Remote; Canada, Remote", false},
		{"Remote (U.S.)", false},
		{"Remote - D.C.; Remote - Toronto", false},
		{"Toronto, Ontario - Remote; Denver, CO - Hybrid", false},
		{"London or San Francisco", false},
		{"Canada or North America", false},

		{"Remote - CA", false},
		{"New Mexico - Remote", false},
		{"Melbourne, FL", false},
		{"Vancouver, Washington", false},
		{"Georgia, Remote", false},

		{"", false},
		{"Remote", false},
		{"Hybrid", false},
		{"Remote, North America", false},
		{"Singapore; Remote", false},
		{"Springfield", false},
		{"Indianapolis", false},
	}
	for _, tt := range tests {
		t.Run(tt.location, func(t *testing.T) {
			if got := outsideUS(tt.location); got != tt.want {
				t.Errorf("outsideUS(%q) = %v, want %v", tt.location, got, tt.want)
			}
		})
	}
}

func TestRemoteUSOnly(t *testing.T) {
	tests := []struct {
		name      string
		locations []string
		want      bool
	}{
		{"US qualifier", []string{"San Francisco", "Remote (US)"}, true},
		{"spelled-out qualifier", []string{"remote (United States)"}, true},
		{"dotted qualifier", []string{"Remote (U.S.)"}, true},
		{"no qualifier", []string{"Remote"}, false},
		{"other country", []string{"Remote (Canada)"}, false},
		{"second remote entry widens it", []string{"Remote (US)", "Remote (Canada)"}, false},
		{"US qualifier on a place that is not remote", []string{"Portland (US)"}, false},
		{"no remote entry", []string{"United States"}, false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := remoteUSOnly(tt.locations); got != tt.want {
				t.Errorf("remoteUSOnly(%q) = %v, want %v", tt.locations, got, tt.want)
			}
		})
	}
}
