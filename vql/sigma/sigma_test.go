package sigma

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Velocidex/ordereddict"
	"github.com/stretchr/testify/suite"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/utils"
	vql_subsystem "www.velocidex.com/golang/velociraptor/vql"
	"www.velocidex.com/golang/velociraptor/vtesting"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
	"www.velocidex.com/golang/vfilter"
	"www.velocidex.com/golang/vfilter/types"

	// For map[string]interface{} protocol
	_ "www.velocidex.com/golang/velociraptor/vql/parsers"
)

type MockQuery struct {
	rows []*ordereddict.Dict
}

func (self *MockQuery) ToString(scope types.Scope) string {
	return "Mock Query"
}

func (self *MockQuery) Eval(ctx context.Context, scope types.Scope) <-chan types.Row {
	output_chan := make(chan vfilter.Row)

	go func() {
		defer close(output_chan)

		for _, r := range self.rows {
			output_chan <- r
		}

	}()

	return output_chan
}

type testCase struct {
	description, rule string
	default_details   string
	fieldmappings     *ordereddict.Dict
	rows              []*ordereddict.Dict
	log_regex         string
	expected_count    int // 0 = unchecked; >0 asserts exact row count
	debug             bool
}

var (
	noopRule = `
title: NoopRule
logsource:
   product: windows
   service: application

detection:
  selection:
     EID:
       - 2

  condition: selection
`

	simpleTemporalCorrelationRule = `
title: Rule1
id: r1
logsource:
  product: windows # Just for testing
  service: security
detection:
    selection_parent:
        ParentImage|endswith:
            - '\tomcat8.exe'
    condition: all of selection_*
---
title: Rule2
id: r2
logsource:
  product: windows # Just for testing
  service: security
detection:
    selection_method:
        cs-method: 'POST'
    condition: all of selection_*
---
title: Both rules
correlation:
  type: temporal
  rules:
    - r1
    - r2
  timespan: 10m
level: high
`

	testRows = []*ordereddict.Dict{
		ordereddict.NewDict().
			Set("Foo", "Bar").
			Set("Integer", 4).
			Set("List", []int64{1, 2, 3}).
			Set("Dict", map[string]interface{}{
				"X": 1, "Y": 2,
			}).
			Set("Baz", "Hello"),
		ordereddict.NewDict().
			Set("System", ordereddict.NewDict().
				Set("EventID", 2)),
	}

	sigmaTestCases = []testCase{
		{
			description: "Match single field",
			rule: `
title: SingleField
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
		},
		{
			description: "Rule With Details",
			rule: `
title: RuleWithDetails
details: This is column Foo=%Foo% Int=%Integer% List=%List% Dict=%Dict%
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: Bar
     Integer: 4
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
		},
		{
			description: "Rule With Details with arrays",
			rule: `
title: RuleWithDetailsWithArrays
# Indexes are 1 based - first element is %Data[1]%
details: This is column Foo=%Data[1]% Bar=%Data[2]% Exceeded=%Data[6]%
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", "Bar").
					Set("Data", []string{"Element1", "Element2"}),
			},
		},
		{
			description: "Default Details in callback",
			rule: `
title: RuleWithDetails
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
			// Show that the default details call back has access to
			// the scope and returns a string with interpolations.
			default_details: "x=>ScopeVar + 'Default Detail Foo=%Foo%'",
		},
		{
			description: "Match field with regex",
			rule: `
title: RegexField
logsource:
   product: windows
   service: application

# Case insensitive Regex matching
detection:
  selection:
     Foo|re: b.r
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
		},
		{
			description: "Match field with logical operators",
			rule: `
title: AndRule
logsource:
   product: windows
   service: application

# Case insensitive Regex matching
detection:
  selection:
     Foo|re: b.r
  selection2:
     Baz|re: h.+lo

  condition: selection and selection2
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
		},
		{
			description: "Match field with logical or operator",
			rule: `
title: OrRule
logsource:
   product: windows
   service: application

# Case insensitive Regex matching
detection:
  selection:
     Foo|re: b.r
  selection2:
     Baz|re: something

  condition: selection or selection2
`,
			fieldmappings: ordereddict.NewDict(),
			rows:          testRows,
		},
		{
			description: "Match simple logsource",
			rule:        noopRule,
			fieldmappings: ordereddict.NewDict().
				Set("EID", "x=>x.System.EventID"),
			rows: testRows,
		},
		{
			description: "Match field with vql operator",
			rule: `
title: VqlRule
logsource:
   product: windows
   service: application

custom_field: Some Custom Field

# VQL modifier can operate on a field or has access to the
# entire rule via the Rule member which also has access
# to custom fields.
detection:
  selection:
     Foo|vql: x=>log(message="Field %v evaluated on Event %v", args=[Rule.AdditionalFields.custom_field, Event])
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", "Bar").
					Set("Baz", "Hello"),
				ordereddict.NewDict().
					Set("Foo", "Baz").
					Set("Baz", "Bye"),
			},
		},
		{
			description: "Match with no condition",
			rule: `
title: NoConditions
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: bar
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", "bar").
					Set("Baz", "Hello"),
			},
		},
		{
			description: "Match with NULL",
			rule: `
title: NullRule
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo: null
     Bar: 1
  condition: selection
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo").
				Set("Bar", "x=>x.Bar"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Bar", 1),
			},
		},
		{
			description: "Unknown modifiers",
			rule: `
title: BadModifiers
logsource:
   product: windows
   service: application

detection:
  selection:
     Foo|somemodifier: XXXX
  condition: selection
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", "Bar"),
			},
			log_regex: "unknown modifier somemodifier",
		},
		{
			description: "All modifier",
			rule: `
title: All Modifiers
logsource:
   product: windows
   service: application

detection:
  contains_all_true:
     Foo|contains|all:
       - a
       - B

  contains_one_of_true:
     Foo|contains:
       - a
       - C

  contains_no_match_false:
     Foo|contains:
       - Z
       - C

  condition: contains_all_true or contains_one_of_true or contains_no_match_false
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", "Bar"),
			},
		},

		// Taken from https://sigmahq.io/docs/basics/modifiers.html
		{
			description: "Test Modifiers",
			rule: `
title: Test Modifiers
logsource:
  product: windows
  service: application

detection:
  contains_all:
     uri|contains|all:
        - '/ecp/default.aspx'
        - '__VIEWSTATEGENERATOR='
        - '__VIEWSTATE='

  cidr_1:
     ip_address1|cidr: 192.0.0.0/8

  # Match any of the CIDR
  cidr_2:
     ip_address2|cidr:
         - 192.168.0.0/23
         - 192.168.1.0/23

  contains:
     fieldname|contains: needle

  contains_any:
     fieldname|contains:
        - needle
        - haystack

  contains_all:
     fieldname|contains|all:
        - needle
        - haystack

  startswith:
     fieldname|startswith: needle

  endswith:
     fieldname|endswith: needle

  gt:
     fieldname_int|gt: 15

  gte:
     fieldname_int|gte: 15

  lt:
     fieldname_int|lt: 15

  lte:
     fieldname_int|lte: 15

  re:
     fieldname|re: .*needle$

  # Any regex should match
  re_multiple:
     fieldname|re:
       - ".*needle$"
       - foobar

  # All regex need to match
  re_multiple_all:
     fieldname|re|all:
       - ".*needle$"
       - is a

  wide:
     CommandLineWide|wide|base64offset|contains: "ping"

  wide_any:
     CommandLineWide|wide|base64offset|contains:
        - ping
        - pong

  # Should match all terms
  wide_all:
     CommandLineWide|wide|base64offset|contains|all:
        - "ping"
        - "pong"

  windash:
     CommandLine|windash|contains:
        - " -param-name "
        - " -f "

  windash_bar:
     CommandLine|windash|contains:
        - " -g "

  windash_emdash:
     CommandLine|windash|contains:
        - " -h "

  windash_all:
     CommandLine|windash|contains|all:
        - " -param-name "
        - " -f "

  # An all modifier without a field name
  naked_all:
     "|all":
       - ping
       - ip_address2

  condition: contains
`,
			debug: true,
			fieldmappings: ordereddict.NewDict().
				Set("uri", "x=>x.uri").
				Set("ip_address1", "x=>x.ip_address1").
				Set("ip_address2", "x=>x.ip_address2").
				Set("fieldname", "x=>x.fieldname").
				Set("fieldname_int", "x=>x.fieldname_int").
				Set("CommandLineWide", "x=>x.CommandLineWide").
				Set("CommandLine", "x=>x.CommandLine"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("uri", "https://1.2.3.4/ecp/default.aspx?__VIEWSTATEGENERATOR=1&__VIEWSTATE=2").
					Set("ip_address1", "192.1.10.1").
					Set("ip_address2", "192.168.0.2").
					Set("fieldname", "needle is a needle").
					Set("fieldname_int", 15).
					// This is a horizontal bar ―
					Set("CommandLine", "ping /f ―g —h ").
					Set("CommandLineWide", base64.StdEncoding.EncodeToString([]byte("p\x00i\x00n\x00g\x00 \x00"))),
			},
		},
		{
			description: "Match single base64offset field",
			rule: `
title: Base64 offsets
logsource:
  product: windows
  service: application

detection:
  selection1:
     Foo|base64offset|contains: hello
  selection2:
     Foo|base64offset|contains: test
  selection3:
    Foo|base64offset|contains|all:
      - sprite
      - pepsi
  selection4:
    Foo|base64offset|contains:
      - velo
      - ciraptorex
  condition: (selection1 and selection2) or selection3 or selection4
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo"),
			debug: true,
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Match", "Should match selection1 and selection2 contains single element").
					Set("Decoded", "jejfjefhellorfriufirtestkdkdg").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("jejfjefhellorfriufirtestkdkdg"))),
				ordereddict.NewDict().
					Set("Match", "Should match selection1 and selection2 contains single element (Shift 1)").
					Set("Decoded", "ejfjefhellorfriufirtestkdkdg").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("ejfjefhellorfriufirtestkdkdg"))),
				ordereddict.NewDict().
					Set("Match", "Should match selection1 and selection2 contains single element (Shift 2)").
					Set("Decoded", "jfjefhellorfriufirtestkdkdg").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("jfjefhellorfriufirtestkdkdg"))),
				ordereddict.NewDict().
					Set("Match", "Should match selection4 with contains one of members").
					Set("Decoded", "kgkrgrgveloefjefe").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("kgkrgrgveloefjefe"))),
				ordereddict.NewDict().
					Set("Match", "Should match selection3 with all").
					Set("Decoded", "kgkrpepsigrgspriteefjefe").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("kgkrpepsigrgspriteefjefe"))),
			},
		},
		{
			description: "One of Condition",
			rule: `
title: One Of
logsource:
  product: windows
  service: application

detection:
  selection1:
     Foo|base64offset|contains: hello
  selection2:
     Foo|base64offset|contains: test
  selection3:
    Foo|base64offset|contains|all:
      - sprite
      - pepsi
  selection4:
    Foo|base64offset|contains:
      - velo
      - ciraptorex
  condition: 1 of selection*
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo"),
			debug: true,
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Match", "Should match selection1 and selection2 contains single element").
					Set("Decoded", "jejfjefhellorfriufirtestkdkdg").
					Set("Foo", base64.StdEncoding.EncodeToString([]byte("jejfjefhellorfriufirtestkdkdg"))),
			},
		},
		{
			description: "Test VQL Events",
			rule: `
title: VQL Events
logsource:
  product: windows
  service: application

detection:
  selection1:
     Foo: 1
  selection2:
     Bar|contains: B

  condition: selection1 and selection2

vql: x=>dict(Foo=1, Bar="Baz")
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo").
				Set("Bar", "x=>x.Bar"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict(),
			},
		},
		{
			description: "Test Conditions",
			rule: `
title: VQL Events
logsource:
  product: windows
  service: application

detection:
  process_creation:
     Proc: 1
  selection_1_1:
     Foo: 1
  selection_1_2:
     Bar|contains: B

  condition: "process_creation and (all of selection_1_* or all of selection_1_*)"
`,
			fieldmappings: ordereddict.NewDict().
				Set("Foo", "x=>x.Foo").
				Set("Bar", "x=>x.Bar").
				Set("Proc", "x=>x.Proc"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", 1).
					Set("Bar", "Baz").
					Set("Proc", 1),
			},
		},
		{
			description: "Automatic Field Mappings",
			rule: `
title: Automatic Field Mappings
logsource:
  product: windows
  service: application

detection:
   automaticField:
      Foo.Bar.Baz|contains: Hello

   condition: automaticField
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", ordereddict.NewDict().
						Set("Bar", ordereddict.NewDict().
							Set("Baz", "Hello world"))),
			},
		},
		{
			description: "Wildcard in selection",
			rule: `
title: Wildcard in selection
logsource:
  product: windows
  service: application

detection:
  selection:
    PipeName: '\Posh*'
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Should match
				ordereddict.NewDict().Set("PipeName", `\PoshAB12CD`),
				// Should not match
				ordereddict.NewDict().Set("PipeName", `\Pipe\Posh`),
			},
		},
		{
			description: "Wildcard in filter",
			rule: `
title: Wildcard in filter
logsource:
  product: windows
  service: application

detection:
  selection:
    DestPort: 135
  filter:
    Application|startswith: '\device\harddiskvolume?\Windows\'
  condition: selection and not filter
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Should match
				ordereddict.NewDict().Set("DestPort", 135).
					Set("Application", `\device\harddiskvolume2\Users\x\evil.exe`),
				// Should be excluded by the filter
				ordereddict.NewDict().Set("DestPort", 135).
					Set("Application", `\device\harddiskvolume2\windows\system32\certsrv.exe`),
			},
		},
		{
			description: "fieldref compares two fields of the event",
			rule: `
title: Fieldref
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|fieldref: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Matches, case insensitive like all string comparisons.
				ordereddict.NewDict().Set("Foo", "abc").Set("Bar", "ABC").Set("Row", 1),
				// Different values.
				ordereddict.NewDict().Set("Foo", "abc").Set("Bar", "abd").Set("Row", 2),
				// The referenced field is missing.
				ordereddict.NewDict().Set("Foo", "abc").Set("Row", 3),
				// The field is missing.
				ordereddict.NewDict().Set("Bar", "abc").Set("Row", 4),
				// Both are missing or null.
				ordereddict.NewDict().Set("Foo", nil).Set("Bar", nil).Set("Row", 5),
				// Numbers.
				ordereddict.NewDict().Set("Foo", 5).Set("Bar", 5).Set("Row", 6),
				ordereddict.NewDict().Set("Foo", 5).Set("Bar", 6).Set("Row", 7),
				// A wildcard of the referenced value is not interpreted.
				ordereddict.NewDict().Set("Foo", "abc").Set("Bar", "a*c").Set("Row", 8),
				ordereddict.NewDict().Set("Foo", "a*c").Set("Bar", "a*c").Set("Row", 9),
				ordereddict.NewDict().Set("Foo", "abc").Set("Bar", "a?c").Set("Row", 10),
				// Backslashes are literal.
				ordereddict.NewDict().Set("Foo", "C:\\Windows\\*").Set("Bar", "C:\\Windows\\*").Set("Row", 11),
				ordereddict.NewDict().Set("Foo", "C:\\Windows\\a").Set("Bar", "C:\\Windows\\*").Set("Row", 12),
			},
		},
		{
			description: "fieldref with a nested field and the default mapping",
			rule: `
title: Fieldref nested
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo.Name|fieldref: Bar.Name
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Foo", ordereddict.NewDict().Set("Name", "x")).
					Set("Bar", ordereddict.NewDict().Set("Name", "x")),
				ordereddict.NewDict().
					Set("Foo", ordereddict.NewDict().Set("Name", "x")).
					Set("Bar", ordereddict.NewDict().Set("Name", "y")),
			},
		},
		{
			description: "fieldref with a field mapping",
			rule: `
title: Fieldref mapping
logsource:
  product: windows
  service: application

detection:
  selection:
    SubjectUser|fieldref: TargetUser
  condition: selection
`,
			fieldmappings: ordereddict.NewDict().
				Set("SubjectUser", "x=>x.EventData.SubjectUserName").
				Set("TargetUser", "x=>x.EventData.TargetUserName"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("EventData", ordereddict.NewDict().
					Set("SubjectUserName", "bob").Set("TargetUserName", "BOB")),
				ordereddict.NewDict().Set("EventData", ordereddict.NewDict().
					Set("SubjectUserName", "bob").Set("TargetUserName", "alice")),
			},
		},
		{
			description: "fieldref with contains, startswith, endswith and all",
			rule: `
title: Fieldref string comparisons
logsource:
  product: windows
  service: application

detection:
  contains:
    Path|fieldref|contains: Name
  startswith:
    Path|fieldref|startswith: Dir
  endswith:
    Path|fieldref|endswith: Name
  all_refs:
    Path|fieldref|contains|all:
      - Name
      - Dir
  condition: contains or startswith or endswith or all_refs
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// contains, startswith and endswith, all
				ordereddict.NewDict().Set("Path", "C:\\Dir\\Name").Set("Name", "name").Set("Dir", "c:\\dir").Set("Row", 1),
				// contains only
				ordereddict.NewDict().Set("Path", "x_Name_y").Set("Name", "Name").Set("Dir", "other").Set("Row", 2),
				// startswith only
				ordereddict.NewDict().Set("Path", "Dir_x").Set("Name", "other").Set("Dir", "Dir").Set("Row", 3),
				// nothing
				ordereddict.NewDict().Set("Path", "abc").Set("Name", "xyz").Set("Dir", "xyz").Set("Row", 4),
				// The referenced values are literals
				ordereddict.NewDict().Set("Path", "abc").Set("Name", "*").Set("Dir", "?").Set("Row", 5),
			},
		},
		{
			description: "fieldref with a numeric comparison",
			rule: `
title: Fieldref numeric
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|fieldref|gt: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", 10).Set("Bar", 9),
				ordereddict.NewDict().Set("Foo", 9).Set("Bar", 10),
				ordereddict.NewDict().Set("Foo", 10).Set("Bar", 10),
			},
		},
		{
			description: "fieldref with an unsupported modifier",
			rule: `
title: Fieldref unsupported
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|fieldref|re: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "a").Set("Bar", "a"),
			},
			log_regex: "modifier re can not be combined with fieldref",
		},
		{
			description: "cased modifier enforces case-sensitive matching",
			rule: `
title: Cased Modifier
logsource:
  product: windows
  service: application

detection:
  exact:
    User|cased: Admin
  cmd:
    CommandLine|contains|cased: -Enc
  prefix:
    Path|startswith|cased: /Tmp/Run*
  condition: exact and cmd and prefix
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Matches all three with exact casing.
				ordereddict.NewDict().Set("User", "Admin").Set("CommandLine", "pwsh -Enc AAA").Set("Path", "/Tmp/Runner").Set("Row", 1),
				// Wrong case on User.
				ordereddict.NewDict().Set("User", "admin").Set("CommandLine", "pwsh -Enc AAA").Set("Path", "/Tmp/Runner").Set("Row", 2),
				// Wrong case on CommandLine flag.
				ordereddict.NewDict().Set("User", "Admin").Set("CommandLine", "pwsh -enc AAA").Set("Path", "/Tmp/Runner").Set("Row", 3),
				// Wrong case on Path prefix wildcard.
				ordereddict.NewDict().Set("User", "Admin").Set("CommandLine", "pwsh -Enc AAA").Set("Path", "/tmp/runner").Set("Row", 4),
			},
		},
		{
			description: "fieldref with cased modifier",
			rule: `
title: Fieldref Cased
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|fieldref|cased: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "Admin").Set("Bar", "Admin").Set("Row", 1),
				ordereddict.NewDict().Set("Foo", "Admin").Set("Bar", "admin").Set("Row", 2),
			},
		},
		{
			description: "cased with an unsupported modifier",
			rule: `
title: Cased unsupported
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|re|cased: "^a$"
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "a"),
			},
			log_regex: "modifier re can not be combined with cased",
		},
		{
			description: "neq modifier matches fields that differ from every value",
			rule: `
title: Neq Modifier
logsource:
  product: windows
  service: application

detection:
  selection:
    User|neq:
      - SYSTEM
      - LOCAL SERVICE
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Equal to the first value.
				ordereddict.NewDict().Set("User", "SYSTEM").Set("Row", 1),
				// Differs from both values.
				ordereddict.NewDict().Set("User", "alice").Set("Row", 2),
				// Equal to the second value, case insensitively.
				ordereddict.NewDict().Set("User", "local service").Set("Row", 3),
				// The field is missing.
				ordereddict.NewDict().Set("Row", 4),
			},
		},
		{
			description: "fieldref with neq modifier",
			rule: `
title: Fieldref Neq
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|fieldref|neq: Bar
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "a").Set("Bar", "a").Set("Row", 1),
				ordereddict.NewDict().Set("Foo", "a").Set("Bar", "b").Set("Row", 2),
			},
		},
		{
			description: "exists modifier checks field presence and absence",
			rule: `
title: Exists Modifier
logsource:
  product: windows
  service: application

detection:
  has_cmd:
    CommandLine|exists: true
  no_parent:
    ParentImage|exists: false
  has_nested:
    Meta.Tag|exists: true
  condition: has_cmd and no_parent and has_nested
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				// Matches: CommandLine is present (even empty), ParentImage is absent, Meta.Tag is present.
				ordereddict.NewDict().
					Set("CommandLine", "").
					Set("Meta", ordereddict.NewDict().Set("Tag", 0)).
					Set("Row", 1),
				// Matches: CommandLine is present, ParentImage is null (absent), Meta.Tag is false (present).
				ordereddict.NewDict().
					Set("CommandLine", "whoami").
					Set("ParentImage", nil).
					Set("Meta", ordereddict.NewDict().Set("Tag", false)).
					Set("Row", 2),
				// Fails: ParentImage exists (even empty string).
				ordereddict.NewDict().
					Set("CommandLine", "whoami").
					Set("ParentImage", "").
					Set("Meta", ordereddict.NewDict().Set("Tag", "x")).
					Set("Row", 3),
				// Fails: CommandLine is missing.
				ordereddict.NewDict().
					Set("Meta", ordereddict.NewDict().Set("Tag", "x")).
					Set("Row", 4),
				// Fails: Meta.Tag is missing.
				ordereddict.NewDict().
					Set("CommandLine", "whoami").
					Set("Meta", ordereddict.NewDict()).
					Set("Row", 5),
			},
		},
		{
			description: "exists modifier with field mapping",
			rule: `
title: Exists With Mapping
logsource:
  product: windows
  service: application

detection:
  selection:
    ParentImage|exists: false
    CommandLine|exists: true
  condition: selection
`,
			fieldmappings: ordereddict.NewDict().
				Set("ParentImage", "x=>x.EventData.ParentImage").
				Set("CommandLine", "x=>x.EventData.CommandLine"),
			rows: []*ordereddict.Dict{
				// Matches: CommandLine present (empty), ParentImage missing.
				ordereddict.NewDict().Set("EventData", ordereddict.NewDict().
					Set("CommandLine", "")).Set("Row", 1),
				// Fails: ParentImage present.
				ordereddict.NewDict().Set("EventData", ordereddict.NewDict().
					Set("CommandLine", "cmd.exe").
					Set("ParentImage", "explorer.exe")).Set("Row", 2),
				// Fails: CommandLine missing.
				ordereddict.NewDict().Set("EventData", ordereddict.NewDict()).Set("Row", 3),
			},
		},
		{
			description: "exists with an unsupported modifier",
			rule: `
title: Exists Unsupported
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|exists|contains: true
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "a"),
			},
			log_regex: "modifier exists can not be combined with other modifiers",
		},
		{
			description: "exists with a non-boolean value",
			rule: `
title: Exists Non-Boolean
logsource:
  product: windows
  service: application

detection:
  selection:
    Foo|exists: "yes"
  condition: selection
`,
			fieldmappings: ordereddict.NewDict(),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().Set("Foo", "a"),
			},
			log_regex: "modifier exists requires a boolean value",
		},
	}
)

type SigmaTestSuite struct {
	suite.Suite
}

func (self *SigmaTestSuite) TestSigmaModifiers() {
	result := ordereddict.NewDict()

	ctx := context.Background()

	plugin := SigmaPlugin{}

	for _, test_case := range sigmaTestCases {
		if false && test_case.description != "Automatic Field Mappings" {
			continue
		}

		scope := vql_subsystem.MakeScope().
			AppendVars(ordereddict.NewDict().Set("ScopeVar", "I'm a scope var:"))
		log_collector := &bytes.Buffer{}
		scope.SetLogger(utils.WriteLogger{Writer: log_collector})

		rows := []types.Row{}
		args := ordereddict.NewDict().
			Set("rules", test_case.rule).
			Set("log_sources", &LogSourceProvider{
				queries: map[string]types.StoredQuery{
					"*/windows/application": &MockQuery{
						rows: test_case.rows,
					},
				},
			}).
			Set("field_mapping", test_case.fieldmappings)

		if test_case.debug {
			args.Set("debug", true)
		}

		if test_case.default_details != "" {
			args.Set("default_details", test_case.default_details)
		}

		for row := range plugin.Call(ctx, scope, args) {
			// Ensure the plugin reports the rule that matched and the
			// match object
			_, pres := scope.Associative(row, "_Rule")
			assert.True(self.T(), pres)

			_, pres = scope.Associative(row, "_Match")
			assert.True(self.T(), pres)

			rows = append(rows, row)
		}

		sort.Slice(rows, func(i, j int) bool {
			serialized1 := json.MustMarshalString(rows[i])
			serialized2 := json.MustMarshalString(rows[j])
			return string(serialized1) < string(serialized2)
		})

		result.Set(test_case.description, rows)

		if test_case.log_regex != "" {
			re := regexp.MustCompile(test_case.log_regex)
			vtesting.WaitUntilWithError(time.Second, self.T(), func() bool {
				return re.MatchString(log_collector.String())
			}, func() string {
				return log_collector.String()
			})
		}
		scope.Close()

		//os.Stderr.Write(log_collector.Bytes())
	}

	goldie.Assert(self.T(), "TestSigma",
		json.MustMarshalIndent(result))
}

var (
	loginEvents = []*ordereddict.Dict{
		ordereddict.NewDict().
			Set("Timestamp", "2024-10-10T12:22:00+10").
			Set("EventID", 4625).
			Set("TargetDomainName", "Domain").
			Set("TargetUserName", "A"),
		ordereddict.NewDict().
			Set("Timestamp", "2024-10-10T12:23:00+10").
			Set("EventID", 4625).
			Set("TargetDomainName", "Domain").
			Set("TargetUserName", "B"),
		ordereddict.NewDict().
			Set("Timestamp", "2024-10-10T12:24:00+10").
			Set("EventID", 4625).
			Set("TargetDomainName", "Domain").
			Set("TargetUserName", "A"),
	}

	base_rule_Failed_logon = `
title: Failed logon
name: failed_logon
description: Detect when logon is failed
logsource:
   product: windows
   service: security
detection:
   selection:
     EventID: 4625
   condition: selection
---
`

	loginEvents_field_mappings = ordereddict.NewDict().
		// Default time attribute should be generated by the log source
		Set("Timestamp", "x=>x.Timestamp").
		Set("EventID", "x=>x.EventID").
		Set("SubjectUserName", "x=>x.SubjectUserName").
		Set("TargetDomainName", "x=>x.TargetDomainName").
		Set("TargetUserName", "x=>x.TargetUserName")

	high_priv_enum = `
title: High-privilege group enumeration
name: privileged_group_enumeration
status: stable
logsource:
  product: windows
  service: security
detection:
  selection:
    EventID: 4799
    TargetUserName:
      - Administrators
      - Remote Desktop Users
      - Remote Management Users
      - Distributed COM Users
  condition: selection
level: informational
falsepositives:
  - Administrative activity
  - Directory assessment tools
---
`

	sigmaCorrelationTestCases = []testCase{
		{
			description: "Correlation Test Too few hits",
			rule: base_rule_Failed_logon + `
title: Multiple failed logons for a single user (possible brute force attack)
correlation:
    type: event_count
    rules:
        - failed_logon # Referenced here
    group-by:
        - TargetUserName
        - TargetDomainName
    timespan: 5m
    condition:
        gte: 3
`,
			fieldmappings: loginEvents_field_mappings,

			// Send 2 login events for user A within 5 minutes
			rows: loginEvents,
		}, {
			description: "Correlation Test Right number of hits",
			rule: base_rule_Failed_logon + `
title: Multiple failed logons for a single user (possible brute force attack)
correlation:
    type: event_count
    rules:
        - failed_logon # Referenced here
    group-by:
        - TargetUserName
        - TargetDomainName
    timespan: 5m
    condition:
        gte: 3

# Make sure the details and enrichment comes from the correlation rule.
details: Detected Multiple Failed Logins
enrichment: x=>x._Correlations
`,
			fieldmappings: loginEvents_field_mappings,

			// Send 3 login events for user A within 5 minutes
			rows: append(loginEvents, ordereddict.NewDict().
				Set("Timestamp", "2024-10-10T12:25:00+10").
				Set("EventID", 4625).
				Set("TargetDomainName", "Domain").
				Set("TargetUserName", "A")),
		}, {

			// Example taken from
			// https://sigmahq.io/docs/meta/correlations.html#value-count
			description: "Correlation Test VALUE_COUNT",
			rule: high_priv_enum + `
title: Enumeration of multiple high-privilege groups by tools like BloodHound
status: stable
correlation:
  type: value_count
  rules:
    - privileged_group_enumeration
  group-by:
    - SubjectUserName
  timespan: 15m
  condition:
    gte: 4
    field: TargetUserName
level: high
falsepositives:
  - Administrative activity
  - Directory assessment tools
`,
			fieldmappings: loginEvents_field_mappings,
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Administrators"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:23:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Remote Desktop Users"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:24:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Remote Management Users"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:25:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Distributed COM Users"),
			},
		}, {

			// Example taken from
			// https://sigmahq.io/docs/meta/correlations.html#temporal
			description: "Correlation Test TEMPORAL",
			rule: `
title: CVE-2023-22518 Exploitation Attempt - Suspicious Confluence Child Process (Windows)
id: 1ddaa9a4-eb0b-4398-a9fe-7b018f9e23db
logsource:
  product: windows # Just for testing
  service: security
detection:
    selection_parent:
        ParentImage|endswith:
            - '\tomcat8.exe'
            - '\tomcat9.exe'
            - '\tomcat10.exe'
        ParentCommandLine|contains: 'confluence'
    selection_child:
        # Note: Only children associated with known campaigns
        - Image|endswith:
              - '\cmd.exe'
              - '\powershell.exe'
        - OriginalFileName:
              - 'Cmd.Exe'
              - 'PowerShell.EXE'
    condition: all of selection_*
---
title: CVE-2023-22518 Exploitation Attempt - Vulnerable Endpoint Connection (Webserver)
id: a902d249-9b9c-4dc4-8fd0-fbe528ef965c
logsource:
  product: windows # Just for testing
  service: security
detection:
    selection_method:
        cs-method: 'POST'
    selection_uris:
        cs-uri-query|contains:
          # Exploitable endpoints
            - '/json/setup-restore-local.action'
            - '/json/setup-restore-progress.action'
            - '/json/setup-restore.action'
            - '/server-info.action'
            - '/setup/setupadministrator.action'
    selection_status:
        # Response code may be indicative of exploitation success, but is not always the case
        sc-status:
            - 200
            - 302
            - 405
    condition: all of selection_*
---
title: CVE-2023-22518 Exploit Chain
correlation:
  type: temporal
  rules:
    - a902d249-9b9c-4dc4-8fd0-fbe528ef965c
    - 1ddaa9a4-eb0b-4398-a9fe-7b018f9e23db
  timespan: 10m
level: high
`,
			fieldmappings: ordereddict.NewDict().
				// Default time attribute should be generated by the log source
				Set("Timestamp", "x=>x.Timestamp").
				Set("ParentImage", "x=>x.ParentImage").
				Set("ParentCommandLine", "x=>x.ParentCommandLine").
				Set("Image", "x=>x.Image").
				Set("OriginalFileName", "x=>x.OriginalFileName").
				Set("cs-method", "x=>x.`cs-method`").
				Set("cs-uri-query", "x=>x.`cs-uri-query`").
				Set("sc-status", "x=>x.`sc-status`"),
			rows: []*ordereddict.Dict{
				// Should trigger 1ddaa9a4-eb0b-4398-a9fe-7b018f9e23db
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat9.exe").
					Set("ParentCommandLine", "confluence").
					Set("Image", "C:\\Windows\\cmd.exe").
					Set("OriginalFileName", "Cmd.Exe"),

				// Should trigger a902d249-9b9c-4dc4-8fd0-fbe528ef965c
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:23:00+10").
					Set("cs-method", "POST").
					Set("cs-uri-query", "/app//json/setup-restore-local.action").
					Set("sc-status", 200),
			},
		}, {
			description: "Correlation Test TEMPORAL Partial match should not fire",
			rule:        simpleTemporalCorrelationRule,
			fieldmappings: ordereddict.NewDict().
				Set("ParentImage", "x=>x.ParentImage").
				Set("cs-method", "x=>x.`cs-method`"),
			rows: []*ordereddict.Dict{
				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:23:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:24:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),
			},
		},
		{
			description: "Correlation Test TEMPORAL Multiple match",
			rule:        simpleTemporalCorrelationRule,
			// The _Correlations result should show all 3 r1 matches
			// and one r2 match
			fieldmappings: ordereddict.NewDict().
				Set("ParentImage", "x=>x.ParentImage").
				Set("cs-method", "x=>x.`cs-method`"),
			rows: []*ordereddict.Dict{
				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:23:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:24:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r2
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:25:00+10").
					Set("cs-method", "POST"),
			},
		}, {
			description: "Correlation Test TEMPORAL Expired match should not fire",
			rule:        simpleTemporalCorrelationRule,
			fieldmappings: ordereddict.NewDict().
				Set("ParentImage", "x=>x.ParentImage").
				Set("cs-method", "x=>x.`cs-method`"),
			rows: []*ordereddict.Dict{
				// Should trigger r1
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("ParentImage", "C:\\Windows\\tomcat8.exe"),

				// Should trigger r2 but more than 10 min later
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:35:00+10").
					Set("cs-method", "POST"),
			},
		}, {
			// Two correlations referencing one source rule must both fire.
			description: "Correlation Test Multiple correlations share one source rule",
			rule: `
title: Marker File Created
id: 11111111-1111-1111-1111-111111111111
name: marker_file_created
logsource:
  product: windows
  service: security
detection:
  selection:
    EventID: 9999
  condition: selection
level: low
---
title: Correlation A
id: aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa
correlation:
  type: event_count
  rules:
    - marker_file_created
  group-by:
    - Computer
  timespan: 10s
  condition:
    gte: 1
level: high
---
title: Correlation B
id: bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb
correlation:
  type: event_count
  rules:
    - marker_file_created
  group-by:
    - Computer
  timespan: 10s
  condition:
    gte: 1
level: high
`,
			fieldmappings: ordereddict.NewDict().
				Set("Timestamp", "x=>x.Timestamp").
				Set("EventID", "x=>x.EventID").
				Set("Computer", "x=>x.Computer"),
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Timestamp", "2026-05-18T12:00:00+10:00").
					Set("EventID", 9999).
					Set("Computer", "test"),
			},
			// One row per correlation rule.
			expected_count: 2,
		}, {
			description: "Correlation Test gt only fires above threshold",
			rule: base_rule_Failed_logon + `
title: Failed logons gt
correlation:
    type: event_count
    rules:
        - failed_logon
    group-by:
        - TargetUserName
    timespan: 5m
    condition:
        gt: 2
`,
			fieldmappings: loginEvents_field_mappings,

			// User A has 3 events and B has 1: only A's third event
			// is above the threshold.
			rows: append(loginEvents, ordereddict.NewDict().
				Set("Timestamp", "2024-10-10T12:25:00+10").
				Set("EventID", 4625).
				Set("TargetDomainName", "Domain").
				Set("TargetUserName", "A")),
			expected_count: 1,
		}, {
			description: "Correlation Test unknown condition operator is rejected",
			rule: base_rule_Failed_logon + `
title: Failed logons typo
correlation:
    type: event_count
    rules:
        - failed_logon
    timespan: 5m
    condition:
        gtt: 1
`,
			fieldmappings: loginEvents_field_mappings,
			rows:          loginEvents,
			log_regex:     `unsupported correlation condition "gtt"`,
		}, {
			description: "Correlation Test VALUE_COUNT with gt",
			rule: high_priv_enum + `
title: Enumeration of more than 2 high-privilege groups
correlation:
  type: value_count
  rules:
    - privileged_group_enumeration
  group-by:
    - SubjectUserName
  timespan: 15m
  condition:
    gt: 2
    field: TargetUserName
`,
			fieldmappings: loginEvents_field_mappings,

			// Fires on the third and fourth distinct groups.
			rows: []*ordereddict.Dict{
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:22:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Administrators"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:23:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Remote Desktop Users"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:24:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Remote Management Users"),
				ordereddict.NewDict().
					Set("Timestamp", "2024-10-10T12:25:00+10").
					Set("EventID", 4799).
					Set("SubjectUserName", "admin").
					Set("TargetUserName", "Distributed COM Users"),
			},
			expected_count: 2,
		},
	}
)

func (self *SigmaTestSuite) TestSigmaCorrelations() {
	result := ordereddict.NewDict()

	ctx := context.Background()

	plugin := SigmaPlugin{}

	for idx, test_case := range sigmaCorrelationTestCases {
		fmt.Printf("Running case: %v: %v\n", idx, test_case.description)

		if false && idx != 2 {
			continue
		}

		scope := vql_subsystem.MakeScope().
			AppendVars(ordereddict.NewDict().Set("ScopeVar", "I'm a scope var:"))

		log_collector := &bytes.Buffer{}
		scope.SetLogger(utils.WriteLogger{Writer: log_collector})

		rows := []types.Row{}
		args := ordereddict.NewDict().
			Set("rules", strings.Split(test_case.rule, "---")).
			Set("log_sources", &LogSourceProvider{
				queries: map[string]types.StoredQuery{
					"*/windows/security": &MockQuery{
						rows: test_case.rows,
					},
				},
			}).
			Set("field_mapping", test_case.fieldmappings)

		if test_case.debug {
			args.Set("debug", true)
		}

		if test_case.default_details != "" {
			args.Set("default_details", test_case.default_details)
		}

		for row := range plugin.Call(ctx, scope, args) {
			rows = append(rows, row)
		}

		sort.Slice(rows, func(i, j int) bool {
			serialized1 := json.MustMarshalString(rows[i])
			serialized2 := json.MustMarshalString(rows[j])
			return string(serialized1) < string(serialized2)
		})

		if test_case.expected_count > 0 {
			assert.Equal(self.T(), test_case.expected_count, len(rows),
				"%s: expected %d rows, got %d",
				test_case.description, test_case.expected_count, len(rows))
		}

		result.Set(test_case.description, rows)

		if test_case.log_regex != "" {
			re := regexp.MustCompile(test_case.log_regex)
			vtesting.WaitUntil(time.Second, self.T(), func() bool {
				return re.MatchString(log_collector.String())
			})
		}
		defer scope.Close()

		//os.Stderr.Write(log_collector.Bytes())
	}

	goldie.Assert(self.T(), "TestSigmaCorrelation",
		json.MustMarshalIndent(result))
}

func TestSigmaPlugin(t *testing.T) {
	suite.Run(t, &SigmaTestSuite{})
}
