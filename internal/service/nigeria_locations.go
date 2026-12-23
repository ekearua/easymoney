package service

import (
	"embed"
	"encoding/json"
	"sort"
)

//go:embed nigeria_locations.json
var nigeriaLocationsFS embed.FS

// NigeriaStates is the sorted list of all Nigerian states and the FCT.
var NigeriaStates []string

// NigeriaLGAsByState maps each state to its LGAs.
var NigeriaLGAsByState = map[string][]string{}

func init() {
	data, err := nigeriaLocationsFS.ReadFile("nigeria_locations.json")
	if err != nil {
		return
	}
	var raw map[string][]string
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	for state, lgas := range raw {
		NigeriaLGAsByState[state] = lgas
		NigeriaStates = append(NigeriaStates, state)
	}
	sort.Strings(NigeriaStates)
}