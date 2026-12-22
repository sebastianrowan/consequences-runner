package hazardproviders

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/USACE/go-consequences/geography"
	gc "github.com/USACE/go-consequences/hazardproviders"
	"github.com/USACE/go-consequences/hazards"
	"github.com/dewberry/gdal"
)

type CHARTLifecycleMultiHazardProvider struct {
	// specify drivers for each?
	arrivals  []time.Time
	depths    []float64
	durations []float64
	erosions  []ErosionProfile
	process   gc.HazardFunction
	bbox      geography.BBox
	geom      gdal.Geometry
}

// create struct to hold the arguments and
type CHARTInfo struct {
	EventsFP              string
	EventsDriver          string
	EventsLayername       string
	ResponsesFP           string
	ResponsesDriver       string
	ResponsesLayername    string
	ReachesFP             string
	ReachesDriver         string
	ReachesLayername      string
	ErosionProfilesFP     string
	ErosionProfilesDriver string
	ErosionProfilesLayer  string
	Lifecycle             int
}

func InitCHART(ssi CHARTInfo) (CHARTLifecycleMultiHazardProvider, error) {

	reaches, err := parseReachesFile(ssi.ReachesFP, ssi.ReachesLayername, ssi.ReachesDriver)
	if err != nil {
		panic(err)
	}
	events, err := parseEventsFile(ssi.EventsFP, ssi.EventsLayername, ssi.EventsDriver)
	if err != nil {
		panic(err)
	}

	//TODO: how to handle case where there are multiple reaches?
	reach := reaches[0]
	reachevents := events[reach.reachID][ssi.Lifecycle]

	// is it preferable to parse WSE and erosion data separately or together in one function?
	// separation is less efficient but easier to test and debug
	add, err := parseResponsesFile(ssi.ResponsesFP, ssi.ResponsesLayername, ssi.ResponsesDriver, len(reachevents), ssi.Lifecycle)
	if err != nil {
		panic(err)
	}
	erosions, err := parseErosionFile(ssi.ErosionProfilesFP, ssi.ErosionProfilesLayer, ssi.ErosionProfilesDriver, reach.reachID, reachevents, ssi.Lifecycle)
	if err != nil {
		panic(err)
	}

	return CHARTLifecycleMultiHazardProvider{
		arrivals:  add.arrivals,
		depths:    add.watersurface,
		durations: add.durations,
		erosions:  erosions,
		process:   gc.ArrivalDepthAndDurationHazardFunction(),
		bbox:      reach.Bbox,
		geom:      reach.Geom,
	}, nil
}

func eventsSchema() []string {
	s := []string{"location_id", "lifecycle", "stormevent_id", "year_offset", "year", "month", "day", "hour", "timestamp", "storm_id"}
	return s
}

func responsesSchema() []string {
	s := []string{"location_id", "date", "stormevent_id", "storm_id", "lifecycle", "stage"}
	return s
}

func reachesSchema() []string {
	s := []string{"Name", "NameAbbreviated", "Note", "NOAAStation", "NOAAStationName", "SavePoint"}
	return s
}

func erosionSchema() []string {
	s := []string{"reach_id", "alternative_id", "lifecycle_id", "profile_id", "stormevent_id", "storm_id", "node_idx", "zb", "zb_pre", "mwl", "Hs", "dz", "eta_max", "Hs_max", "dz_init"}
	return s
}

type Reach struct {
	reachID   string
	reachName string
	Bbox      geography.BBox
	Geom      gdal.Geometry
}

func parseReachesFile(filepath string, layername string, driver string) ([]Reach, error) {
	var ret = []Reach{}

	d := gdal.OGRDriverByName(driver)
	ds, dsok := d.Open(filepath, int(gdal.ReadOnly))
	if !dsok {
		return ret, errors.New("error opening reaches file of type " + driver)
	}

	var layer gdal.Layer
	if layername != "" {
		layer = ds.LayerByName(layername)
	} else {
		layer = ds.LayerByIndex(0)
	}
	def := layer.Definition()
	s := reachesSchema()
	sIDX := make([]int, len(s))

	for i, f := range s {
		idx := def.FieldIndex(f)

		if idx < 0 {
			return ret, errors.New("gdal dataset at path " + filepath + " Expected field named " + f + " none was found")
		}
		sIDX[i] = idx
	}

	fc, _ := layer.FeatureCount(true)
	ret = make([]Reach, fc)

	for i := range fc {
		feat := layer.NextFeature()
		if feat != nil {
			//NOTE: "Name", "NameAbbreviated", "Note", "NOAAStation", "NOAAStationName", "SavePoint", "geom"
			reach_id := feat.FieldAsString(sIDX[1])
			reach_name := feat.FieldAsString(sIDX[0])
			geom := feat.Geometry()
			env := geom.Envelope()
			xmin := env.MinX()
			xmax := env.MaxX()
			ymin := env.MinY()
			ymax := env.MaxY()
			bb := geography.BBox{Bbox: []float64{xmin, ymin, xmax, ymax}}
			ret[i] = Reach{reachID: reach_id, reachName: reach_name, Geom: geom, Bbox: bb}
		}
	}

	return ret, nil
}

func parseEventsFile(filepath string, layername string, driver string) (map[string]map[int][]string, error) {
	ret := make(map[string]map[int][]string) // map[location_id]map[lifecycle][]storm_ids

	d := gdal.OGRDriverByName(driver)
	ds, dsok := d.Open(filepath, int(gdal.ReadOnly))
	if !dsok {
		return ret, errors.New("error opening events file of type " + driver)
	}

	var layer gdal.Layer
	if layername != "" {
		layer = ds.LayerByName(layername)
	} else {
		layer = ds.LayerByIndex(0)
	}
	def := layer.Definition()
	s := eventsSchema()
	sIDX := make([]int, len(s))

	for i, f := range s {
		idx := def.FieldIndex(f)
		if idx < 0 {
			return ret, errors.New("gdal dataset at path " + filepath + " Expected field named " + f + " none was found")
		}
		sIDX[i] = idx
	}

	fc, _ := layer.FeatureCount(true)

	for range fc {
		feat := layer.NextFeature()
		if feat != nil {
			//NOTE: "location_id", "lifecycle","stormevent_id", "year_offset", "year", "month", "day", "hour", "timestamp", "storm_id"
			loc_id := feat.FieldAsString(sIDX[0])
			lifecycle := feat.FieldAsInteger(sIDX[1])
			storm_id := feat.FieldAsString(sIDX[2])

			if ret[loc_id] == nil {
				ret[loc_id] = make(map[int][]string)
			}
			if ret[loc_id][lifecycle] == nil {
				ret[loc_id][lifecycle] = []string{storm_id}
			} else {
				ret[loc_id][lifecycle] = append(ret[loc_id][lifecycle], storm_id)
			}
		}
	}

	return ret, nil
}

type ErosionProfile struct {
	lifecycle     int
	stormevent_id string
	layer         gdal.Layer
}

type ADDInfo struct {
	storm_ids    []string
	arrivals     []time.Time
	watersurface []float64
	durations    []float64
}

type ADDEInfo struct {
	storm_ids    []string
	arrivals     []time.Time
	watersurface []float64
	durations    []float64
	erosions     []ErosionProfile
}

func parseResponses(ci CHARTInfo, n int) (ADDEInfo, error) {
	arrivals := make([]time.Time, n)
	watersurface := make([]float64, n)
	durations := make([]float64, n)
	erosions := make([]ErosionProfile, n)
	ret := ADDEInfo{
		arrivals:     arrivals,
		watersurface: watersurface,
		durations:    durations,
		erosions:     erosions,
	}

	de := gdal.OGRDriverByName(ci.ErosionProfilesDriver)
	dse, ok := de.Open(ci.ErosionProfilesFP, int(gdal.ReadOnly))
	if !ok {
		return ret, errors.New("error opening erosion profiles file of type " + ci.ErosionProfilesDriver)
	}

	dr := gdal.OGRDriverByName(ci.ResponsesDriver)
	dsr, ok := dr.Open(ci.ResponsesFP, int(gdal.ReadOnly))
	if !ok {
		return ret, errors.New("error opening responses file of type " + ci.ResponsesDriver)
	}

	var rlayer gdal.Layer

	if ci.ResponsesLayername != "" {
		rlayer = dsr.LayerByName(ci.ResponsesLayername)
	} else {
		rlayer = dsr.LayerByIndex(0)
	}
	def := rlayer.Definition()

	s := responsesSchema()
	sIDX := make([]int, len(s))

	for i, f := range s {
		idx := def.FieldIndex(f)
		if idx < 0 {
			return ret, errors.New("gdal dataset at path " + ci.ResponsesFP + " Expected field named " + f + " none was found")
		}
		sIDX[i] = idx
	}

	fc, _ := rlayer.FeatureCount(true)
	// fmt.Printf("The layer has %v features\n", fc)
	var curStormIndex int = 0
	var curStormID string
	var curStormLifecycle int //
	var curStormStart time.Time
	var curStormEnd time.Time
	var curStormPeakStage float64

	for i := range fc {
		feat := rlayer.NextFeature()
		if feat != nil {
			var date_i time.Time
			date_i, dtok := feat.FieldAsDateTime(sIDX[1])
			if !dtok {
				// GDAL doesn't seem to recognize DateTime strings in csv files as DateTimes
				fmt.Println("Failed to parse date field as DateTime. Attempting to parse from string with format 'YYYY-MM-DD HH:MM:SS'")
				ds := feat.FieldAsString(sIDX[1])
				var err error
				date_i, err = time.Parse("2006-01-02 15:04:05", ds)
				if err != nil {
					panic(err)
				}
			}

			storm_id := feat.FieldAsString(sIDX[2])
			lifecycle_i := feat.FieldAsInteger(sIDX[4])
			//TODO: handle NA values for stage
			stage_i := feat.FieldAsFloat64(sIDX[5])

			if storm_id == curStormID {
				curStormEnd = date_i
				if stage_i > curStormPeakStage {
					curStormPeakStage = stage_i
					// curStormPeakTime = date_i
				}
			} else {
				// we've reached a new storm in the series
				// save results from previous storm
				if i > 0 { // can't save previous storm if we're on row 0
					if curStormLifecycle == ci.Lifecycle { // not handling multiple lifecycles currently

						//create the erosion profile for this storm
						sql_query := fmt.Sprintf("SELECT * FROM %s WHERE stormevent_id = %s AND lifecycle_id = %d", ci.ErosionProfilesLayer, curStormID, curStormLifecycle)
						erosion_layer := dse.ExecuteSQL(sql_query, gdal.Geometry{}, "SQLITE")
						erosion_profile := ErosionProfile{lifecycle: curStormLifecycle, stormevent_id: curStormID, layer: erosion_layer}

						ret.arrivals[curStormIndex] = curStormStart
						ret.watersurface[curStormIndex] = curStormPeakStage
						duration := curStormEnd.Sub(curStormStart)
						ret.durations[curStormIndex] = duration.Hours() / 24.0
						ret.erosions[curStormIndex] = erosion_profile
						curStormIndex++
					}
				}
				// reset all tracking variables to current row
				curStormID = storm_id
				curStormLifecycle = lifecycle_i
				curStormStart = date_i
				curStormEnd = date_i
				curStormPeakStage = stage_i
				// curStormPeakTime = date_i
			}
		}
	}
	ret.arrivals[curStormIndex] = curStormStart
	ret.watersurface[curStormIndex] = curStormPeakStage
	duration := curStormEnd.Sub(curStormStart)
	ret.durations[curStormIndex] = duration.Hours() / 24.0
	sql_query := fmt.Sprintf("SELECT * FROM %s WHERE stormevent_id = %s AND lifecycle_id = %d", ci.ErosionProfilesLayer, curStormID, curStormLifecycle)
	erosion_layer := dse.ExecuteSQL(sql_query, gdal.Geometry{}, "SQLITE")
	erosion_profile := ErosionProfile{lifecycle: curStormLifecycle, stormevent_id: curStormID, layer: erosion_layer}
	ret.erosions[curStormIndex] = erosion_profile
	return ret, nil
}

func parseResponsesFile(filepath string, layername string, driver string, n int, lifecycle int) (ADDEInfo, error) {

	arrivals := make([]time.Time, n)
	watersurface := make([]float64, n)
	durations := make([]float64, n)
	ret := ADDEInfo{
		arrivals:     arrivals,
		watersurface: watersurface,
		durations:    durations,
	}

	d := gdal.OGRDriverByName(driver)

	ds, dsok := d.Open(filepath, int(gdal.ReadOnly))
	if !dsok {
		return ret, errors.New("error opening responses file of type " + driver)
	}

	var layer gdal.Layer
	if layername != "" {
		layer = ds.LayerByName(layername)
	} else {
		layer = ds.LayerByIndex(0)
	}
	def := layer.Definition()

	s := responsesSchema()
	sIDX := make([]int, len(s))

	for i, f := range s {
		idx := def.FieldIndex(f)
		if idx < 0 {
			return ret, errors.New("gdal dataset at path " + filepath + " Expected field named " + f + " none was found")
		}
		sIDX[i] = idx
	}

	fc, _ := layer.FeatureCount(true)
	// fmt.Printf("The layer has %v features\n", fc)
	var curStormIndex int = 0
	var curStormID string
	var curStormLifecycle int //
	var curStormStart time.Time
	var curStormEnd time.Time
	var curStormPeakStage float64

	for i := range fc {
		feat := layer.NextFeature()
		if feat != nil {
			var date_i time.Time
			date_i, dtok := feat.FieldAsDateTime(sIDX[1])
			if !dtok {
				// GDAL doesn't seem to recognize DateTime strings in csv files as DateTimes
				fmt.Println("Failed to parse date field as DateTime. Attempting to parse from string with format 'YYYY-MM-DD HH:MM:SS'")
				ds := feat.FieldAsString(sIDX[1])
				var err error
				date_i, err = time.Parse("2006-01-02 15:04:05", ds)
				if err != nil {
					panic(err)
				}
			}

			storm_id := feat.FieldAsString(sIDX[2])
			lifecycle_i := feat.FieldAsInteger(sIDX[4])
			//TODO: handle NA values for stage
			stage_i := feat.FieldAsFloat64(sIDX[5])

			if storm_id == curStormID {
				curStormEnd = date_i
				if stage_i > curStormPeakStage {
					curStormPeakStage = stage_i
					// curStormPeakTime = date_i
				}
			} else {
				// we've reached a new storm in the series
				// save results from previous storm
				if i > 0 { // can't save previous storm if we're on row 0
					if curStormLifecycle == lifecycle { // not handling multiple lifecycles currently
						ret.arrivals[curStormIndex] = curStormStart
						ret.watersurface[curStormIndex] = curStormPeakStage
						duration := curStormEnd.Sub(curStormStart)
						ret.durations[curStormIndex] = duration.Hours() / 24.0
						curStormIndex++
					}
				}
				// reset all tracking variables to current row
				curStormID = storm_id
				curStormLifecycle = lifecycle_i
				curStormStart = date_i
				curStormEnd = date_i
				curStormPeakStage = stage_i
				// curStormPeakTime = date_i
			}
		}
	}
	ret.arrivals[curStormIndex] = curStormStart
	ret.watersurface[curStormIndex] = curStormPeakStage
	duration := curStormEnd.Sub(curStormStart)
	ret.durations[curStormIndex] = duration.Hours() / 24.0
	return ret, nil
}

func parseErosionFile(filepath string, layername string, driver string, reach_id string, events []string, lifecycle int) ([]ErosionProfile, error) {

	n := len(events)
	erosions := make([]ErosionProfile, n)
	d := gdal.OGRDriverByName(driver)
	ds, dsok := d.Open(filepath, int(gdal.ReadOnly))
	if !dsok {
		return erosions, errors.New("error opening reaches file of type " + driver)
	}

	for i, eventid := range events {
		sql_query := fmt.Sprintf("SELECT * FROM %s WHERE stormevent_id = %s AND lifecycle_id = %d AND reach_id = '%s'", layername, eventid, lifecycle, reach_id)
		erosion_layer := ds.ExecuteSQL(sql_query, gdal.Geometry{}, "SQLITE")
		erosions[i] = ErosionProfile{lifecycle: lifecycle, stormevent_id: eventid, layer: erosion_layer}
	}

	return erosions, nil
}

func (c CHARTLifecycleMultiHazardProvider) Close() {
	// what goes here after switching to using gdal?
}

// depthsAboveGround converts the reach's water-surface elevations into depths
// at one structure.
func depthsAboveGround(depths []float64, groundElevation float64) []float64 {
	adjusted := make([]float64, len(depths))
	for i, d := range depths {
		adjusted[i] = d - groundElevation
	}
	return adjusted
}

func (c CHARTLifecycleMultiHazardProvider) Hazard(l geography.Location) (hazards.HazardEvent, error) {
	var hm hazards.ArrivalDepthandDurationEventMulti

	for i, d := range c.depths {
		erosion, err := c.erosions[i].ErosionPercent(l)
		if err != nil {
			panic(err)
		}

		hd := hazards.HazardData{
			Depth:       d - l.Z(0),
			Velocity:    0,
			ArrivalTime: c.arrivals[i],
			Erosion:     erosion,
			Duration:    c.durations[i],
			WaveHeight:  0,
			Salinity:    false,
			Qualitative: "",
		}
		var h hazards.HazardEvent
		h, err = c.process(hd, h)
		if err != nil {
			panic(err)
		}
		hm.Append(h.(hazards.ArrivalDepthandDurationEvent))
	}
	test_geom := gdal.Create(gdal.GT_Point)
	test_geom.AddPoint(l.Point(0))

	if !c.geom.Contains(test_geom) {
		return &hm, errors.New("Provided hazard location is outside the reach boundary")
	} else {
		return &hm, nil
	}
}

func (c CHARTLifecycleMultiHazardProvider) HazardBoundary() (geography.BBox, error) {
	return c.bbox, nil
}

func (e ErosionProfile) ErosionPercent(l geography.Location) (float64, error) {
	structure_length := 10.0
	dz_threshold := 0

	pt := gdal.Create(gdal.GT_Point)
	pt.AddPoint(l.Point(0))

	def := e.layer.Definition()
	s := erosionSchema()
	fieldIDs := make(map[string]int, len(s))
	for _, f := range s {
		idx := def.FieldIndex(f)
		if idx < 0 {
			return -999, fmt.Errorf("Error reading erosion layer. Expected field named %s was not found.", f)
		}
		fieldIDs[f] = idx // Is this sensical? It is just recreating def.FieldIndex(), except we have insurance that all the fields in erosionSchema are present.
	}

	e.layer.SetSpatialFilter(pt) // select all features whose envelopes contain the point
	var fid int
	var pid string
	fc, _ := e.layer.FeatureCount(true)

	switch {
	case fc == 0:
		return -999.0, errors.New("No erosion information at location.") //should we define an error type to check later? We don't want to end compute for inundation because we have an error here.
	case fc == 1:
		feat := e.layer.NextFeature()
		fid = feat.FieldAsInteger(fieldIDs["node_idx"])
		pid = feat.FieldAsString(fieldIDs["profile_id"])
	case fc > 1:
		for range fc {
			feat := e.layer.NextFeature()

			if feat != nil {
				geom := feat.Geometry()
				if geom.Intersects(pt) {
					fid = feat.FieldAsInteger(fieldIDs["node_idx"])
					pid = feat.FieldAsString(fieldIDs["profile_id"])
				}
			}

			// feat.Destroy()
		}
	}
	e.layer.SetSpatialFilter(gdal.Geometry{}) // use null geometry to clear spatial filter

	//sanity check: remove after testing. Should be 6002
	fc, _ = e.layer.FeatureCount(true)
	low_id := int(math.Floor(float64(fid) - structure_length/2))
	high_id := int(math.Floor(float64(fid) + structure_length/2))
	filterQuery := fmt.Sprintf("profile_id = '%s' AND node_idx > %d AND node_idx <= %d", pid, low_id, high_id)
	e.layer.SetAttributeFilter(filterQuery)

	fc, _ = e.layer.FeatureCount(true)
	valid_feature_count := 0
	fail_count := 0
	for range fc {
		feat := e.layer.NextFeature()
		if feat != nil {
			valid_feature_count++
			dz := feat.FieldAsFloat64(fieldIDs["dz"])
			if dz < float64(dz_threshold) {
				fail_count++
			}
		}
	}

	pe := float64(fail_count) / float64(valid_feature_count)
	return float64(pe), nil
}
