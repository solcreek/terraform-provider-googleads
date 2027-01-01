// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/solcreek/terraform-provider-googleads/internal/googleads"
)

// apiSchema is what Google publishes about the API; see scripts/update-api-schema.sh.
type apiSchema struct {
	Selectable []string                       `json:"selectable"`
	Schemas    map[string]map[string]apiField `json:"schemas"`
}

type apiField struct {
	Type      string   `json:"type"`
	Ref       string   `json:"ref"`
	Items     string   `json:"items"`
	Enum      []string `json:"enum"`
	ReadOnly  bool     `json:"readOnly"`
	Immutable bool     `json:"immutable"`
}

var loadSchema = sync.OnceValue(func() apiSchema {
	body, err := os.ReadFile("testdata/" + googleads.Version + ".json")
	if err != nil {
		panic(err)
	}
	var s apiSchema
	if err := json.Unmarshal(body, &s); err != nil {
		panic(err)
	}
	return s
})

// lookup finds the field at a path in snake_case below a message.
func (s apiSchema) lookup(message, path string) (apiField, bool) {
	var f apiField
	for i, name := range strings.Split(path, ".") {
		if i > 0 {
			if f.Ref == "" {
				return f, false
			}
			message = f.Ref
		}
		var ok bool
		if f, ok = s.Schemas[message][googleads.Camel(name)]; !ok {
			return f, false
		}
	}
	return f, true
}

type jsonObject = map[string]any

// kindOf tells how a collection of the API behaves, where the published schema
// does not say. It is written from the documentation, not from the specs.
type kindOf struct {
	resource, message string
	composite         []string // fields whose IDs make up the resource name; "" is a new ID
	status            bool     // removal sets the status REMOVED
	required          []string
	oneof             []string // exactly one is set
	typeField         string
	types             map[string]string // member of the oneof to type, where the name differs
	unique            string            // field that no other object of the collection repeats
	defaults          jsonObject
}

var bidding = []string{"manualCpc", "maximizeConversions", "maximizeConversionValue", "targetCpa", "targetRoas", "targetSpend", "targetImpressionShare"}

var kinds = map[string]kindOf{
	"campaignBudgets": {resource: "campaign_budget", message: "CampaignBudget", status: true, unique: "name",
		defaults: jsonObject{"status": "ENABLED", "type": "STANDARD"}},
	"campaigns": {resource: "campaign", message: "Campaign", status: true, unique: "name",
		required: []string{"name", "advertisingChannelType", "campaignBudget", "containsEuPoliticalAdvertising"},
		oneof:    append([]string{"biddingStrategy"}, bidding...), typeField: "biddingStrategyType",
		defaults: jsonObject{
			"startDateTime":        "2027-01-01 00:00:00",
			"networkSettings":      jsonObject{"targetGoogleSearch": true, "targetSearchNetwork": true, "targetContentNetwork": false},
			"geoTargetTypeSetting": jsonObject{"positiveGeoTargetType": "PRESENCE_OR_INTEREST", "negativeGeoTargetType": "PRESENCE"},
		}},
	"adGroups": {resource: "ad_group", message: "AdGroup", status: true, required: []string{"name", "campaign"},
		defaults: jsonObject{"type": "SEARCH_STANDARD", "cpcBidMicros": "10000"}},
	"adGroupAds":      {resource: "ad_group_ad", message: "AdGroupAd", status: true, composite: []string{"adGroup", ""}, required: []string{"adGroup", "ad"}},
	"adGroupCriteria": {resource: "ad_group_criterion", message: "AdGroupCriterion", status: true, composite: []string{"adGroup", ""}, required: []string{"adGroup"}, typeField: "type", oneof: []string{"keyword", "userList", "ageRange", "gender", "parentalStatus", "incomeRange"}},
	"campaignCriteria": {resource: "campaign_criterion", message: "CampaignCriterion", status: true, composite: []string{"campaign", ""}, required: []string{"campaign"}, typeField: "type",
		oneof: []string{"location", "language", "keyword", "device", "adSchedule", "ipBlock", "proximity"}, defaults: jsonObject{"status": "ENABLED"}},
	"biddingStrategies": {resource: "bidding_strategy", message: "BiddingStrategy", status: true, required: []string{"name"}, oneof: bidding[1:], typeField: "type",
		unique: "name", defaults: jsonObject{"status": "ENABLED"}},
	"conversionActions": {resource: "conversion_action", message: "ConversionAction", status: true, required: []string{"name", "type"}, unique: "name",
		defaults: jsonObject{
			"countingType": "MANY_PER_CLICK", "primaryForGoal": true, "clickThroughLookbackWindowDays": "30", "viewThroughLookbackWindowDays": "1",
			"valueSettings":            jsonObject{"defaultValue": 1.0, "defaultCurrencyCode": "TWD"},
			"attributionModelSettings": jsonObject{"attributionModel": "GOOGLE_SEARCH_ATTRIBUTION_DATA_DRIVEN", "dataDrivenModelStatus": "AVAILABLE"},
			"tagSnippets": []any{jsonObject{"type": "WEBPAGE", "pageFormat": "HTML", "globalSiteTag": "<script>/* tag */</script>",
				"eventSnippet": "<script>/* event */</script>"}},
		}},
	"sharedSets":     {resource: "shared_set", message: "SharedSet", status: true, required: []string{"name", "type"}, unique: "name", defaults: jsonObject{"status": "ENABLED"}},
	"sharedCriteria": {resource: "shared_criterion", message: "SharedCriterion", composite: []string{"sharedSet", ""}, required: []string{"sharedSet"}, typeField: "type", oneof: []string{"keyword", "placement"}},
	"campaignSharedSets": {resource: "campaign_shared_set", message: "CampaignSharedSet", status: true, composite: []string{"campaign", "sharedSet"},
		required: []string{"campaign", "sharedSet"}, defaults: jsonObject{"status": "ENABLED"}},
	"customerNegativeCriteria": {resource: "customer_negative_criterion", message: "CustomerNegativeCriterion", composite: []string{""}, typeField: "type",
		oneof: []string{"negativeKeywordList", "placement", "ipBlock", "youtubeChannel", "mobileApplication", "contentLabel"}},
	"labels":         {resource: "label", message: "Label", status: true, required: []string{"name"}, unique: "name", defaults: jsonObject{"status": "ENABLED", "textLabel": jsonObject{"backgroundColor": "#FFFFFF"}}},
	"campaignLabels": {resource: "campaign_label", message: "CampaignLabel", composite: []string{"campaign", "label"}, required: []string{"campaign", "label"}},
	"adGroupLabels":  {resource: "ad_group_label", message: "AdGroupLabel", composite: []string{"adGroup", "label"}, required: []string{"adGroup", "label"}},
	"assets": {resource: "asset", message: "Asset", typeField: "type", oneof: []string{"sitelinkAsset", "calloutAsset", "structuredSnippetAsset", "callAsset"},
		types: map[string]string{"sitelinkAsset": "SITELINK", "calloutAsset": "CALLOUT", "structuredSnippetAsset": "STRUCTURED_SNIPPET", "callAsset": "CALL"}},
	"campaignAssets": {resource: "campaign_asset", message: "CampaignAsset", status: true, composite: []string{"campaign", "asset", "fieldType"}, required: []string{"campaign", "asset", "fieldType"}},
	"adGroupAssets":  {resource: "ad_group_asset", message: "AdGroupAsset", status: true, composite: []string{"adGroup", "asset", "fieldType"}, required: []string{"adGroup", "asset", "fieldType"}},
	"customerAssets": {resource: "customer_asset", message: "CustomerAsset", status: true, composite: []string{"asset", "fieldType"}, required: []string{"asset", "fieldType"}},
}

// attributed lists the other resources whose fields a query can select.
var attributed = map[string][]string{
	"ad_group": {"campaign"}, "ad_group_ad": {"ad_group", "campaign"}, "ad_group_criterion": {"ad_group", "campaign"},
	"campaign_criterion": {"campaign"}, "campaign_asset": {"campaign", "asset"}, "ad_group_asset": {"ad_group", "campaign", "asset"},
	"customer_asset": {"asset"}, "shared_criterion": {"shared_set"}, "campaign_shared_set": {"campaign", "shared_set"},
	"campaign_label": {"campaign", "label"}, "ad_group_label": {"ad_group", "campaign", "label"},
}

// fakeAds is an in-memory version of the REST interface. It checks requests
// against the published schema, and refuses what the documentation rules out.
// It shows that the provider speaks the API as documented, not how the real
// API behaves beyond that.
type fakeAds struct {
	*httptest.Server
	t *testing.T

	mu       sync.Mutex
	objects  map[string]jsonObject
	nextID   int
	queries  []string
	mutates  []string // "create campaigns", "update campaigns name,status", ...
	override func(w http.ResponseWriter, path string, body jsonObject) bool
}

const testCustomer = "1234567890"

func newFakeAds(t *testing.T) *fakeAds {
	t.Helper()
	f := &fakeAds{t: t, objects: map[string]jsonObject{}, nextID: 100}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

type fakeError struct {
	status               int
	code, message, field string
}

func (e *fakeError) write(w http.ResponseWriter) {
	group, code, _ := strings.Cut(e.code, ".")
	path := []any{}
	for name := range strings.SplitSeq(e.field, ".") {
		if name != "" {
			path = append(path, jsonObject{"fieldName": name})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(jsonObject{"error": jsonObject{
		"code": e.status, "message": "Request contains an invalid argument.", "status": "INVALID_ARGUMENT",
		"details": []any{jsonObject{
			"@type": "type.googleapis.com/google.ads.googleads.v26.errors.GoogleAdsFailure", "requestId": "test-request",
			"errors": []any{jsonObject{"errorCode": jsonObject{group: code}, "message": e.message, "location": jsonObject{"fieldPathElements": path}}},
		}},
	}})
}

func refuse(code, field, format string, args ...any) *fakeError {
	return &fakeError{status: http.StatusBadRequest, code: code, field: field, message: fmt.Sprintf(format, args...)}
}

var mutatePath = regexp.MustCompile(`^/v26/customers/([0-9]{10})/([A-Za-z]+):(mutate|search)$`)

func (f *fakeAds) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body jsonObject
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			refuse("requestError.UNKNOWN", "", "invalid JSON: %v", err).write(w)
			return
		}
	}
	if f.override != nil && f.override(w, r.URL.Path, body) {
		return
	}
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v26/customers:listAccessibleCustomers" {
		reply(jsonObject{"resourceNames": []string{"customers/9876543210", "customers/" + testCustomer}})
		return
	}
	m := mutatePath.FindStringSubmatch(r.URL.Path)
	if m == nil || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if m[3] == "search" {
		query, _ := body["query"].(string)
		f.queries = append(f.queries, query)
		rows, failure := f.search(m[1], query)
		if failure != nil {
			failure.write(w)
			return
		}
		reply(jsonObject{"results": rows, "fieldMask": "x"})
		return
	}
	operations, _ := body["operations"].([]any)
	if len(operations) != 1 || len(body) != 1 {
		refuse("requestError.UNKNOWN", "operations", "expected one operation, got %s", raw).write(w)
		return
	}
	name, failure := f.mutate(m[1], m[2], operations[0].(jsonObject))
	if failure != nil {
		failure.write(w)
		return
	}
	reply(jsonObject{"results": []any{jsonObject{"resourceName": name}}})
}

func (f *fakeAds) mutate(customer, collection string, op jsonObject) (string, *fakeError) {
	prefix := "customers/" + customer + "/"
	kind, known := kinds[collection]
	if !known && collection != "ads" {
		return "", refuse("requestError.UNKNOWN", "", "no collection %s", collection)
	}
	if name, ok := op["remove"].(string); ok {
		f.mutates = append(f.mutates, "remove "+collection)
		o, failure := f.existing(name, prefix+collection+"/")
		if failure != nil {
			return "", failure
		}
		if collection == "assets" || collection == "ads" {
			return "", refuse("requestError.UNKNOWN", "remove", "%s cannot be removed", collection)
		}
		for _, other := range f.objects {
			if other["status"] != "REMOVED" && (other["campaignBudget"] == name || other["biddingStrategy"] == name) {
				return "", refuse("campaignBudgetError.CAMPAIGN_BUDGET_IN_USE", "", "%s is in use", name)
			}
		}
		if kind.status {
			o["status"] = "REMOVED"
		} else {
			delete(f.objects, name)
		}
		return name, nil
	}
	if o, ok := op["create"].(jsonObject); ok {
		f.mutates = append(f.mutates, "create "+collection)
		if !known {
			return "", refuse("requestError.UNKNOWN", "create", "%s cannot be created", collection)
		}
		return f.create(customer, collection, kind, o)
	}
	o, ok := op["update"].(jsonObject)
	mask, _ := op["updateMask"].(string)
	if !ok || mask == "" {
		return "", refuse("fieldMaskError.FIELD_MASK_MISSING", "updateMask", "the field mask is missing")
	}
	f.mutates = append(f.mutates, "update "+collection+" "+mask)
	name, _ := o["resourceName"].(string)
	if collection == "ads" {
		for _, parent := range f.objects {
			if ad, ok := parent["ad"].(jsonObject); ok && ad["resourceName"] == name {
				return name, f.update("Ad", nil, ad, o, mask)
			}
		}
		return "", refuse("mutateError.RESOURCE_NOT_FOUND", "", "no ad %s", name)
	}
	current, failure := f.existing(name, prefix+collection+"/")
	if failure != nil {
		return "", failure
	}
	if failure := f.update(kind.message, kind.oneof, current, o, mask); failure != nil {
		return "", failure
	}
	f.derive(kind, current)
	return name, nil
}

func (f *fakeAds) existing(name, prefix string) (jsonObject, *fakeError) {
	o, ok := f.objects[name]
	if !ok || !strings.HasPrefix(name, prefix) {
		return nil, refuse("mutateError.RESOURCE_NOT_FOUND", "", "Resource was not found.")
	}
	if o["status"] == "REMOVED" {
		return nil, refuse("contextError.OPERATION_NOT_PERMITTED_FOR_REMOVED_RESOURCE", "", "The operation is not allowed for removed resources.")
	}
	return o, nil
}

func (f *fakeAds) create(customer, collection string, kind kindOf, o jsonObject) (string, *fakeError) {
	prefix := "customers/" + customer + "/"
	if failure := f.check(kind.message, o, ""); failure != nil {
		return "", failure
	}
	for _, name := range kind.required {
		if o[name] == nil {
			return "", refuse("fieldError.REQUIRED", name, "The required field was not present.")
		}
	}
	if kind.oneof != nil {
		set := slices.DeleteFunc(slices.Clone(kind.oneof), func(n string) bool { return o[n] == nil })
		if len(set) != 1 {
			return "", refuse("fieldError.REQUIRED", "", "expected one of %v, got %v", kind.oneof, set)
		}
	}
	// Every reference has to name an object of the same account.
	for field, v := range o {
		if s, ok := v.(string); ok && strings.HasPrefix(s, "customers/") {
			if _, failure := f.existing(s, prefix); failure != nil {
				failure.field = field
				return "", failure
			}
		}
	}
	if kind.unique != "" && o[kind.unique] != nil {
		for name, other := range f.objects {
			if strings.HasPrefix(name, prefix+collection+"/") && other["status"] != "REMOVED" && other[kind.unique] == o[kind.unique] {
				return "", refuse(collection+"Error.DUPLICATE_NAME", kind.unique, "%v is already in use", o[kind.unique])
			}
		}
	}
	f.nextID++
	id := strconv.Itoa(f.nextID)
	parts := []string{id}
	if kind.composite != nil {
		parts = nil
		for _, field := range kind.composite {
			switch v, _ := o[field].(string); {
			case field == "":
				parts = append(parts, id)
			case strings.HasPrefix(v, "customers/"):
				parts = append(parts, v[strings.LastIndex(v, "/")+1:])
			default:
				parts = append(parts, v)
			}
		}
	}
	name := prefix + collection + "/" + strings.Join(parts, "~")
	if old := f.objects[name]; old != nil && old["status"] != "REMOVED" {
		return "", refuse("mutateError.RESOURCE_ALREADY_EXISTS", "", "%s exists", name)
	}
	merge(o, kind.defaults)
	o["resourceName"] = name
	if ad, ok := o["ad"].(jsonObject); ok {
		if ad["finalUrls"] == nil {
			return "", refuse("adError.MISSING_FINAL_URL", "ad.finalUrls", "a final URL is required")
		}
		ad["resourceName"], ad["type"] = prefix+"ads/"+id, "RESPONSIVE_SEARCH_AD"
	}
	// A budget that is not shared gets the name of its campaign.
	if budget, ok := f.objects[fmt.Sprint(o["campaignBudget"])]; ok && budget["explicitlyShared"] == false {
		budget["name"] = o["name"]
	}
	f.derive(kind, o)
	f.objects[name] = o
	return name, nil
}

// derive sets the output-only type from the member that is set.
func (f *fakeAds) derive(kind kindOf, o jsonObject) {
	if kind.typeField == "" {
		return
	}
	for _, member := range kind.oneof {
		if o[member] == nil {
			continue
		}
		if member == "biddingStrategy" {
			o[kind.typeField] = f.objects[o[member].(string)]["type"]
		} else if t := kind.types[member]; t != "" {
			o[kind.typeField] = t
		} else {
			o[kind.typeField] = strings.ToUpper(regexp.MustCompile(`[A-Z]`).ReplaceAllString(member, "_$0"))
		}
	}
}

func merge(o, defaults jsonObject) {
	for k, v := range defaults {
		if m, ok := v.(jsonObject); ok {
			child, ok := o[k].(jsonObject)
			if !ok {
				child = jsonObject{}
				o[k] = child
			}
			merge(child, m)
		} else if o[k] == nil {
			o[k] = v
		}
	}
}

// check validates an object of a request against the schema of its message.
func (f *fakeAds) check(message string, o jsonObject, prefix string) *fakeError {
	fields := loadSchema().Schemas[message]
	for name, v := range o {
		path := strings.TrimPrefix(prefix+"."+name, ".")
		field, ok := fields[name]
		if !ok {
			return refuse("requestError.UNKNOWN", path, "Unknown name %q in %s: Cannot find field.", name, message)
		}
		if field.ReadOnly {
			return refuse("fieldError.IMMUTABLE_FIELD", path, "The field is output only.")
		}
		values := []any{v}
		kind := field.Type
		ref := field.Ref
		if field.Type == "array" {
			if values, ok = v.([]any); !ok {
				return refuse("requestError.UNKNOWN", path, "expected an array, got %v", v)
			}
			if kind = field.Items; kind != "string" {
				ref = field.Items
			}
		}
		for _, v := range values {
			valid := false
			switch x := v.(type) {
			case jsonObject:
				if ref != "" {
					if failure := f.check(ref, x, path); failure != nil {
						return failure
					}
					valid = true
				}
			case string:
				if kind == "int64" {
					_, err := strconv.ParseInt(x, 10, 64)
					valid = err == nil
				} else {
					valid = kind == "string" && (len(field.Enum) == 0 || slices.Contains(field.Enum, x))
				}
			case float64:
				valid = kind == "number" || kind == "integer" && x == float64(int64(x))
			case bool:
				valid = kind == "boolean"
			}
			if !valid {
				return refuse("requestError.UNKNOWN", path, "Invalid value (%s %s): %v", kind, ref, v)
			}
		}
	}
	return nil
}

func (f *fakeAds) update(message string, oneof []string, current, o jsonObject, mask string) *fakeError {
	s := loadSchema()
	values := maps.Clone(o)
	delete(values, "resourceName")
	if failure := f.check(message, values, ""); failure != nil {
		return failure
	}
	paths := strings.Split(mask, ",")
	for _, path := range paths {
		field, ok := s.lookup(message, path)
		if !ok {
			return refuse("fieldMaskError.FIELD_NOT_FOUND", path, "The field mask contained an invalid field: %q.", path)
		}
		if field.Ref != "" && len(s.Schemas[field.Ref]) > 0 {
			return refuse("fieldMaskError.FIELD_HAS_SUBFIELDS", path, "The field mask updated a field with subfields: %q.", path)
		}
		top, _ := s.lookup(message, strings.Split(path, ".")[0])
		if field.Immutable || field.ReadOnly || top.Immutable || top.ReadOnly {
			return refuse("fieldError.IMMUTABLE_FIELD", path, "The field's value is immutable: %q.", path)
		}
		// Setting one member of a oneof clears the others.
		if member := googleads.Camel(strings.Split(path, ".")[0]); slices.Contains(oneof, member) && o[member] != nil {
			for _, other := range oneof {
				if other != member {
					delete(current, other)
				}
			}
		}
		set(current, path, googleads.Row(o).Value(path))
	}
	// The real API ignores a value that the mask does not name. Here it is an
	// error, because the provider would believe that it changed something.
	for _, leaf := range leavesOf(values, "") {
		if !slices.ContainsFunc(paths, func(p string) bool {
			p = googleads.Camel(p)
			return leaf == p || strings.HasPrefix(leaf, p+".")
		}) {
			return refuse("fieldMaskError.FIELD_MASK_MISSING", leaf, "%s is set but not in the field mask %q", leaf, mask)
		}
	}
	if oneof != nil && !slices.ContainsFunc(oneof, func(m string) bool { return current[m] != nil }) {
		return refuse("fieldError.REQUIRED", "", "none of %v is set any more", oneof)
	}
	return nil
}

func set(o jsonObject, path string, v any) {
	names := strings.Split(path, ".")
	for _, name := range names[:len(names)-1] {
		name = googleads.Camel(name)
		child, ok := o[name].(jsonObject)
		if !ok {
			child = jsonObject{}
			o[name] = child
		}
		o = child
	}
	last := googleads.Camel(names[len(names)-1])
	if v == nil {
		delete(o, last)
	} else {
		o[last] = v
	}
}

func leavesOf(o jsonObject, prefix string) []string {
	var out []string
	for name, v := range o {
		if m, ok := v.(jsonObject); ok {
			out = append(out, leavesOf(m, prefix+name+".")...)
		} else {
			out = append(out, prefix+name)
		}
	}
	return out
}

var (
	queryPattern = regexp.MustCompile(`^SELECT (.+) FROM ([a-z_]+)(?: WHERE ([a-z_.]+) IN \('(.+)'\))?$`)
	customerRow  = jsonObject{
		"resourceName": "customers/" + testCustomer, "descriptiveName": "Example", "currencyCode": "TWD", "timeZone": "Asia/Taipei",
		"status": "ENABLED", "autoTaggingEnabled": true, "testAccount": true,
	}
)

func (f *fakeAds) search(customer, query string) ([]any, *fakeError) {
	m := queryPattern.FindStringSubmatch(query)
	if m == nil {
		return nil, refuse("queryError.UNEXPECTED_INPUT", "", "cannot parse %q", query)
	}
	fields, resource := strings.Split(m[1], ", "), m[2]
	for _, field := range fields {
		of, _, _ := strings.Cut(field, ".")
		if !slices.Contains(loadSchema().Selectable, field) || of != resource && !slices.Contains(attributed[resource], of) {
			return nil, refuse("queryError.UNRECOGNIZED_FIELD", "", "Unrecognized field in the query: %q.", field)
		}
	}
	rows := []any{}
	emit := func(sources map[string]jsonObject) {
		row := jsonObject{}
		for _, field := range fields {
			of, path, _ := strings.Cut(field, ".")
			v := googleads.Row(sources[of]).Value(path)
			if v == nil || v == false {
				continue // as in the JSON of a message whose field is not set
			}
			set(row, field, v)
		}
		rows = append(rows, row)
	}
	if resource == "customer" {
		emit(map[string]jsonObject{"customer": customerRow})
		return rows, nil
	}
	if m[3] != resource+".resource_name" {
		return nil, refuse("queryError.UNEXPECTED_INPUT", "", "unsupported condition in %q", query)
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(strings.Split(m[4], "', '")))) {
		o := f.objects[name]
		if o == nil || !strings.HasPrefix(name, "customers/"+customer+"/") {
			continue
		}
		sources := map[string]jsonObject{resource: o}
		for _, of := range attributed[resource] {
			reference, _ := o[googleads.Camel(of)].(string)
			if reference == "" { // the campaign of an ad group
				reference, _ = sources["ad_group"]["campaign"].(string)
			}
			sources[of] = f.objects[reference]
		}
		emit(sources)
	}
	return rows, nil
}

// one returns the only object of a collection that is not removed.
func (f *fakeAds) one(collection string) jsonObject {
	f.mu.Lock()
	defer f.mu.Unlock()
	var found []jsonObject
	for name, o := range f.objects {
		if strings.Contains(name, "/"+collection+"/") && o["status"] != "REMOVED" {
			found = append(found, o)
		}
	}
	if len(found) != 1 {
		f.t.Errorf("expected one object in %s, got %d", collection, len(found))
		return jsonObject{}
	}
	return found[0]
}

// change edits the only object of a collection, as somebody else would.
func (f *fakeAds) change(collection string, edit func(jsonObject)) func() {
	return func() {
		o := f.one(collection)
		f.mu.Lock()
		defer f.mu.Unlock()
		edit(o)
	}
}

// reset forgets the requests so far.
func (f *fakeAds) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries, f.mutates = nil, nil
}
