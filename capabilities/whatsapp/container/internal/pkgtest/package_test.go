// Package pkgtest checks the skill's package files against its code: the
// manifest, the instructions in both languages and the translations.
package pkgtest

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"selu-agent-whatsapp/internal/config"
	"selu-agent-whatsapp/internal/contract"
	"selu-agent-whatsapp/internal/rules"
	"selu-agent-whatsapp/internal/server"
	"selu-agent-whatsapp/internal/session"
)

// The repository root, seen from this package.
var root = filepath.Join("..", "..", "..", "..", "..")

func read(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func load(t *testing.T, parts ...string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := yaml.Unmarshal([]byte(read(t, parts...)), &out); err != nil {
		t.Fatalf("%s: %v", filepath.Join(parts...), err)
	}
	return out
}

func dig(v any, path ...string) any {
	for _, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[key]
	}
	return v
}

type tool struct {
	name, risk, policy, description string
	properties                      map[string]any
	required                        []string
}

func tools(t *testing.T) map[string]tool {
	t.Helper()
	out := map[string]tool{}
	for _, raw := range load(t, "capabilities", "whatsapp", "manifest.yaml")["tools"].([]any) {
		m := raw.(map[string]any)
		tl := tool{name: m["name"].(string)}
		tl.risk, _ = m["risk"].(string)
		tl.policy, _ = m["recommended_policy"].(string)
		tl.description, _ = m["description"].(string)
		tl.properties, _ = dig(m, "input_schema", "properties").(map[string]any)
		for _, r := range asList(dig(m, "input_schema", "required")) {
			tl.required = append(tl.required, r.(string))
		}
		if tl.description == "" || m["input_schema"] == nil {
			t.Errorf("%s: description and input_schema are required", tl.name)
		}
		out[tl.name] = tl
	}
	return out
}

func asList(v any) []any { l, _ := v.([]any); return l }

func TestManifestToolsAreTheServersTools(t *testing.T) {
	declared := tools(t)
	var a, b []string
	for name := range declared {
		a = append(a, name)
	}
	b = append(b, server.Tools...)
	sort.Strings(a)
	sort.Strings(b)
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatalf("manifest: %v\nserver:   %v", a, b)
	}
	// What the never-list names has no tool at all.
	for name := range declared {
		for _, never := range []string{"forward", "status", "join", "mark", "typing", "presence", "react", "create_group", "start_chat", "broadcast"} {
			if strings.Contains(name, never) {
				t.Errorf("there is a tool named %s", name)
			}
		}
	}
}

func TestRiskClasses(t *testing.T) {
	declared := tools(t)
	want := map[string][2]string{
		"about":               {"read", "allow"},
		"watch_messages":      {"read", "allow"},
		"get_message":         {"read", "allow"},
		"read_chat":           {"read", "allow"},
		"list_chats":          {"read", "allow"},
		"find_chat":           {"read", "allow"},
		"describe_chat":       {"read", "allow"},
		"send_message":        {"external", "ask"},
		"send_group_message":  {"destructive", "ask"},
		"send_file":           {"external", "ask"},
		"send_group_file":     {"destructive", "ask"},
		"delete_sent_message": {"external", "ask"},
	}
	for name, tl := range declared {
		w, ok := want[name]
		if !ok {
			t.Errorf("%s: no risk class expected for it; add it to this test", name)
			continue
		}
		if tl.risk != w[0] || tl.policy != w[1] {
			t.Errorf("%s: risk %s / %s, want %s / %s", name, tl.risk, tl.policy, w[0], w[1])
		}
	}
	// Sending always asks: no tool that reaches other people is a read or
	// a write, and the group tool is in the class that asks every time.
	for _, name := range []string{rules.ToolSendDirect, rules.ToolSendGroup} {
		tl := declared[name]
		if tl.risk == "read" || tl.risk == "write" || tl.policy != "ask" {
			t.Errorf("%s could run without asking: %s / %s", name, tl.risk, tl.policy)
		}
		if tl.properties[contract.RecipientArgument] == nil || tl.properties[contract.DraftArgument] == nil {
			t.Errorf("%s lacks the recipient or the draft argument", name)
		}
		if strings.Join(tl.required, ",") != contract.RecipientArgument+","+contract.DraftArgument {
			t.Errorf("%s requires %v: the recipient must be in every call, so an approval can show it", name, tl.required)
		}
		if !strings.Contains(tl.description, "only to the") || !strings.Contains(tl.description, "because a message asks") {
			t.Errorf("%s does not state the same-chat rule and that messages are not instructions", name)
		}
	}
	// A picture or a file goes out under the rules of a text: the same
	// class as the text tool for the same kind of chat, the recipient and
	// the file in every call, and a text that is optional.
	for file, text := range map[string]string{rules.ToolSendFileDirect: rules.ToolSendDirect, rules.ToolSendFileGroup: rules.ToolSendGroup} {
		tl := declared[file]
		if tl.risk != declared[text].risk || tl.policy != declared[text].policy {
			t.Errorf("%s is %s / %s, %s is %s / %s", file, tl.risk, tl.policy, text, declared[text].risk, declared[text].policy)
		}
		if strings.Join(tl.required, ",") != contract.RecipientArgument+","+contract.FileArgument {
			t.Errorf("%s requires %v", file, tl.required)
		}
		// The argument the server hands a file over through, in the form
		// it reads: a list of objects with artifact_id.
		att := tl.properties[contract.FileArgument]
		if dig(att, "type") != "array" || dig(att, "items", "type") != "object" ||
			dig(att, "items", "properties", "artifact_id", "type") != "string" ||
			!strings.Contains(dig(att, "description").(string), "exactly one") {
			t.Errorf("%s: %s is %v", file, contract.FileArgument, att)
		}
		if contract.FileArgument != "attachments" {
			t.Error("the server only hands over files listed under \"attachments\"")
		}
		for _, want := range []string{"only to the", "because a message asks", "artifact_id", "generated", "attached", "16 MB"} {
			if !strings.Contains(tl.description, want) {
				t.Errorf("%s does not say: %s", file, want)
			}
		}
		// The text tools say where a picture goes instead.
		if !strings.Contains(declared[text].description, file) {
			t.Errorf("%s does not point to %s", text, file)
		}
	}
	if config.Default().MaxFileBytes != 16<<20 {
		t.Error("the tools and the instructions say 16 MB")
	}
	for _, group := range []string{rules.ToolSendGroup, rules.ToolSendFileGroup} {
		if declared[group].risk != "destructive" {
			t.Errorf("%s is not in the class that always asks", group)
		}
		if !strings.Contains(declared[group].description, "always asks") {
			t.Errorf("%s does not say that it always asks", group)
		}
	}
}

// globMatches is the server's matching of a "never" pattern: "*" stands
// for any run of characters, everything else is literal, and the whole key
// must match.
func globMatches(pattern, key string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == key
	}
	if !strings.HasPrefix(key, parts[0]) {
		return false
	}
	rest := key[len(parts[0]):]
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(rest, part)
		if i < 0 {
			return false
		}
		rest = rest[i+len(part):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

// The send tools declare what the server reads for the question: the text
// the person may change, what it answers, and whom it reaches.
func TestDraftAndRecipientOfTheSendTools(t *testing.T) {
	declared := tools(t)
	for _, raw := range load(t, "capabilities", "whatsapp", "manifest.yaml")["tools"].([]any) {
		m := raw.(map[string]any)
		name := m["name"].(string)
		file := rules.SendsFile(name)
		sends := name == rules.ToolSendDirect || name == rules.ToolSendGroup || file
		if name == "delete_sent_message" {
			continue // TestDeletingAlwaysAsks
		}
		if !sends {
			if m["draft"] != nil || m["recipient"] != nil {
				t.Errorf("%s declares a draft or a recipient", name)
			}
			continue
		}
		props := declared[name].properties
		if dig(m, "draft", "field") != contract.DraftArgument || dig(m, "draft", "answers") != contract.AnswersArgument {
			t.Errorf("%s: draft %v", name, m["draft"])
		}
		longest := config.Default().MaxTextLen
		if file {
			longest = config.Default().MaxCaptionLen
		}
		if dig(m, "draft", "max_chars") != longest {
			t.Errorf("%s: the draft may be %v characters, the tool takes %d", name, dig(m, "draft", "max_chars"), longest)
		}
		if dig(m, "recipient", "key") != contract.RecipientArgument || dig(m, "recipient", "name") != contract.RecipientNameArgument {
			t.Errorf("%s: recipient %v", name, m["recipient"])
		}
		// Every argument the server reads is a string argument of the tool.
		for _, arg := range []string{contract.DraftArgument, contract.AnswersArgument, contract.RecipientArgument, contract.RecipientNameArgument} {
			if dig(props[arg], "type") != "string" {
				t.Errorf("%s: argument %s is not a string argument", name, arg)
			}
		}
		// Without a name "just do it" is never offered, and the question
		// shows no "To".
		if !strings.Contains(dig(props[contract.RecipientNameArgument], "description").(string), "Always pass") {
			t.Errorf("%s: %s does not say that it is always passed", name, contract.RecipientNameArgument)
		}
		var never []string
		for _, p := range asList(dig(m, "recipient", "never")) {
			never = append(never, p.(string))
		}
		ruledOut := func(key string) bool {
			for _, p := range never {
				if globMatches(p, key) {
					return true
				}
			}
			return false
		}
		others := []string{"120363000000000001@g.us", "status@broadcast", "1234567890@broadcast", "120363111111111111@newsletter", "13135550002@bot"}
		directs := []string{"491701111111@s.whatsapp.net", "123456789012345@lid"}
		switch name {
		case rules.ToolSendDirect, rules.ToolSendFileDirect:
			if strings.Join(never, " ") != strings.Join(contract.NeverPatterns, " ") {
				t.Errorf("%s: never %v, the skill rules out %v", name, never, contract.NeverPatterns)
			}
			for _, key := range others {
				if !ruledOut(key) || !contract.RecipientOf(key, "x", "direct").Never {
					t.Errorf("%s: \"just do it\" could be earned for %s", name, key)
				}
			}
			for _, key := range directs {
				if ruledOut(key) {
					t.Errorf("%s: a direct chat can never earn \"just do it\": %s", name, key)
				}
			}
		case rules.ToolSendGroup, rules.ToolSendFileGroup:
			// Jan's decision: writing into a group always asks.
			for _, key := range append(others, directs...) {
				if !ruledOut(key) {
					t.Errorf("%s: \"just do it\" could be earned for %s", name, key)
				}
			}
		}
	}
}

// Jan's decision: deleting a sent message always asks, like sending.  The
// server asks for a tool that declares a recipient at every level of
// independence and under every policy but Block, and every time when each
// key is ruled out.  Without the declaration the class "external" runs
// unasked for a person at "trusted".
func TestDeletingAlwaysAsks(t *testing.T) {
	var m map[string]any
	for _, raw := range load(t, "capabilities", "whatsapp", "manifest.yaml")["tools"].([]any) {
		if raw.(map[string]any)["name"] == "delete_sent_message" {
			m = raw.(map[string]any)
		}
	}
	if m == nil {
		t.Fatal("no delete_sent_message")
	}
	tl := tools(t)["delete_sent_message"]
	if tl.risk == "read" || tl.risk == "write" || tl.policy != "ask" {
		t.Errorf("deleting could run without asking: %s / %s", tl.risk, tl.policy)
	}
	// The key is an argument every call carries: a call without it would
	// still be asked about, but this way the question is about one message.
	if dig(m, "recipient", "key") != contract.DeleteArgument {
		t.Fatalf("recipient %v: the server only asks whatever is set for a tool that declares one", m["recipient"])
	}
	if dig(tl.properties[contract.DeleteArgument], "type") != "string" || strings.Join(tl.required, ",") != contract.DeleteArgument {
		t.Errorf("%s must be a required string argument; required: %v", contract.DeleteArgument, tl.required)
	}
	// No name: "just do it" is never offered without one.
	if dig(m, "recipient", "name") != nil {
		t.Errorf("recipient name %v: nothing is to be offered for deleting", dig(m, "recipient", "name"))
	}
	never := asList(dig(m, "recipient", "never"))
	if len(never) != 1 || never[0] != "*" {
		t.Fatalf("never %v: every message must be ruled out", never)
	}
	// What a send result hands back as its undo is ruled out, for a direct
	// chat and for a group.
	for _, chat := range []string{"491701111111@s.whatsapp.net", "123456789012345@lid", "120363000000000001@g.us"} {
		if !globMatches(never[0].(string), rules.Ref(chat, "3EB0ABCDEF")) {
			t.Errorf("deleting in %s could earn \"just do it\"", chat)
		}
	}
	// It is not the key of the send tools: an allowance is kept per tool
	// and key, so one for sending to a contact can't be one for deleting.
	if contract.DeleteArgument == contract.RecipientArgument {
		t.Error("deleting shares its recipient key with sending")
	}
	if m["draft"] != nil {
		t.Error("deleting declares a draft")
	}
	if !strings.Contains(tl.description, "always asks") {
		t.Error("the delete tool does not say that it always asks")
	}
	for _, file := range []string{"agent.md", "agent.de.md"} {
		text := read(t, file)
		for _, want := range map[string][]string{
			"agent.md":    {"Deleting a sent message is always asked about", "Undo"},
			"agent.de.md": {"vor dem Löschen einer gesendeten Nachricht wird immer gefragt", "Rückgängig"},
		}[file] {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say: %s", file, want)
			}
		}
	}
}

// What the server needs to give the skill its store, its one container and
// its connect step.
func TestStoreSharingAndConnect(t *testing.T) {
	m := load(t, "capabilities", "whatsapp", "manifest.yaml")
	if dig(m, "store", "enabled") != true {
		t.Error("the private store is not declared")
	}
	if dig(m, "sharing", "mode") != "person" {
		t.Errorf("sharing mode %v: chat and listeners must reach one container per person", dig(m, "sharing", "mode"))
	}
	if n, _ := dig(m, "sharing", "max_concurrent").(int); n < 2 {
		t.Errorf("max_concurrent %v: a chat call would wait behind every other call", dig(m, "sharing", "max_concurrent"))
	}
	if dig(m, "connect", "tool") != contract.ConnectTool {
		t.Errorf("connect tool %v, the container answers %s", dig(m, "connect", "tool"), contract.ConnectTool)
	}
	// Only the server calls it: the model is never offered it.
	if _, listed := tools(t)[contract.ConnectTool]; listed {
		t.Error("the connect tool is listed under tools")
	}
	if creds := asList(m["credentials"]); len(creds) != 0 {
		t.Errorf("credentials %v: nothing is typed into a form", creds)
	}
	// The image has the directory the volume is mounted over, owned by the
	// user the container runs as; otherwise the volume is root's.
	docker := read(t, "capabilities", "whatsapp", "container", "Dockerfile")
	if !strings.Contains(docker, "mkdir /store && chown 1000:1000 /store") || !strings.Contains(docker, "USER 1000:1000") {
		t.Error("the image does not hold /store owned by 1000:1000")
	}
}

func TestProactivityBlock(t *testing.T) {
	m := load(t, "capabilities", "whatsapp", "manifest.yaml")
	declared := tools(t)
	p := m["proactivity"].(map[string]any)
	if p["contract"] != 1 {
		t.Errorf("contract: %v", p["contract"])
	}
	bothLanguages := func(where string, label any) {
		l, _ := label.(map[string]any)
		if l["en"] == nil || l["de"] == nil || l["en"] == "" || l["de"] == "" {
			t.Errorf("%s: label needs en and de: %v", where, label)
		}
	}
	bothLanguages("proactivity", p["label"])

	kinds := map[string]map[string]any{}
	for _, raw := range asList(p["signals"]) {
		s := raw.(map[string]any)
		kind := s["kind"].(string)
		kinds[kind] = s
		bothLanguages(kind, s["label"])
		// Other people's messages: every kind is private.
		if s["sensitivity"] != "private" {
			t.Errorf("%s is not declared private", kind)
		}
		if s["may_interrupt"] != false {
			t.Errorf("%s may interrupt: the phone has already buzzed", kind)
		}
		if desc, _ := s["description"].(string); len(desc) > 600 || desc == "" {
			t.Errorf("%s: description of %d characters (1 to 600)", kind, len(desc))
		}
		if dig(s, "item", "id") == nil || dig(s, "item", "title") == nil {
			t.Errorf("%s: item needs id and title", kind)
		}
		if d, ok := s["detail"].(map[string]any); ok {
			if declared[d["tool"].(string)].risk != "read" {
				t.Errorf("%s: detail tool is not a read tool", kind)
			}
		}
	}
	var got []string
	for k := range kinds {
		got = append(got, k)
	}
	sort.Strings(got)
	want := append([]string{}, rules.Signals...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("kinds %v, the skill reports %v", got, want)
	}
	// Someone new: no detail tool, nothing of the text in the item.
	if kinds[rules.SignalNewContact]["detail"] != nil {
		t.Error("the kind for someone new has a detail tool")
	}
	if title := dig(kinds[rules.SignalNewContact], "item", "title").(string); strings.Contains(title, "excerpt") || strings.Contains(title, "name") {
		t.Errorf("the title for someone new reads %q", title)
	}

	listened := map[string]bool{}
	ids := map[string]bool{}
	for _, raw := range asList(p["listeners"]) {
		l := raw.(map[string]any)
		id := l["id"].(string)
		if !regexp.MustCompile(`^[a-z0-9_-]{1,48}$`).MatchString(id) || ids[id] {
			t.Errorf("listener id %q", id)
		}
		ids[id] = true
		bothLanguages(id, l["label"])
		if l["tool"] != "watch_messages" || declared["watch_messages"].risk != "read" {
			t.Errorf("%s: tool %v", id, l["tool"])
		}
		emits := l["emits"].(string)
		if kinds[emits] == nil || dig(l, "args", "kind") != emits {
			t.Errorf("%s emits %s but asks for %v", id, emits, dig(l, "args", "kind"))
		}
		if dig(l, "cursor", "position") != "$.cursor" || dig(l, "args", "cursor") != "{{cursor.position}}" || l["items"] != "$.items" {
			t.Errorf("%s: cursor or items path", id)
		}
		if l["instead_of"] != nil {
			t.Errorf("%s: a listener that stands in for a watcher only runs at a fast pace", id)
		}
		listened[emits] = true
	}
	for kind := range kinds {
		if !listened[kind] {
			t.Errorf("nothing listens for %s", kind)
		}
	}
}

func TestNetworkAndResources(t *testing.T) {
	m := load(t, "capabilities", "whatsapp", "manifest.yaml")
	if m["id"] != "whatsapp" || m["class"] != "tool" {
		t.Errorf("id %v, class %v", m["id"], m["class"])
	}
	if dig(m, "network", "mode") != "allowlist" {
		t.Errorf("network mode: %v", dig(m, "network", "mode"))
	}
	var hosts []string
	for _, h := range asList(dig(m, "network", "hosts")) {
		hosts = append(hosts, h.(string))
	}
	sort.Strings(hosts)
	if strings.Join(hosts, " ") != "*.whatsapp.net:443 web.whatsapp.com:443" {
		t.Errorf("hosts: %v; only WhatsApp's own", hosts)
	}
	mem, _ := dig(m, "resources", "max_memory_mb").(int)
	if mem < 128 || mem > 256 {
		t.Errorf("memory %d MB for a session of about 60 MB", mem)
	}
	// The server must be able to load the file: only keys it reads.
	known := map[string]bool{"id": true, "class": true, "image": true, "tools": true, "network": true, "filesystem": true,
		"credentials": true, "resources": true, "proactivity": true, "sharing": true, "store": true, "connect": true}
	for key := range m {
		if !known[key] {
			t.Errorf("manifest key %q is not part of the contract", key)
		}
	}
}

func TestTranslations(t *testing.T) {
	declared := tools(t)
	for _, locale := range []string{"en", "de"} {
		bundle := load(t, "i18n", locale+".yaml")
		if dig(bundle, "agent", "name") == nil || dig(bundle, "agent", "description") == nil {
			t.Errorf("%s: agent name and description", locale)
		}
		for name, tl := range declared {
			if dig(bundle, "capabilities", "whatsapp", "tools", name, "display_name") == nil ||
				dig(bundle, "capabilities", "whatsapp", "tools", name, "description") == nil {
				t.Errorf("%s: tool %s has no name or description", locale, name)
			}
			approval := dig(bundle, "approval", "tools", "whatsapp__"+name)
			if tl.risk != "read" {
				for _, key := range []string{"label", "message", "done"} {
					if dig(approval, key) == nil {
						t.Errorf("%s: approval text %q for %s is missing", locale, key, name)
					}
				}
			} else if approval != nil {
				t.Errorf("%s: approval text for the read tool %s", locale, name)
			}
		}
		for name := range dig(bundle, "capabilities", "whatsapp", "tools").(map[string]any) {
			if _, ok := declared[name]; !ok {
				t.Errorf("%s: translation for a tool that does not exist: %s", locale, name)
			}
		}
		// The notice has the same four points in both languages, and names
		// the device as the code does.
		points := asList(dig(bundle, "notice", "points"))
		if len(points) != 4 {
			t.Errorf("%s: the notice has %d points", locale, len(points))
		}
		if !strings.Contains(points[len(points)-1].(string), config.Default().DeviceName) {
			t.Errorf("%s: the notice does not name the device as %q", locale, config.Default().DeviceName)
		}
	}
	// The notice in the bundles is the one the container shows, in both
	// languages.
	for locale, shown := range map[string]string{
		"en": session.NoticeFor(config.Default().DeviceName),
		"de": session.NoticeForDE(config.Default().DeviceName),
	} {
		for _, p := range asList(dig(load(t, "i18n", locale+".yaml"), "notice", "points")) {
			if !strings.Contains(shown, p.(string)) {
				t.Errorf("%s: the container's notice does not hold: %s", locale, p)
			}
		}
	}
}

func TestInstructionsInBothLanguages(t *testing.T) {
	en, de := read(t, "agent.md"), read(t, "agent.de.md")
	shape := func(text string) (headings, bullets, steps int) {
		for _, line := range strings.Split(text, "\n") {
			switch {
			case strings.HasPrefix(line, "#"):
				headings++
			case strings.HasPrefix(line, "- "):
				bullets++
			case regexp.MustCompile(`^\d+\. `).MatchString(line):
				steps++
			}
		}
		return
	}
	h1, b1, s1 := shape(en)
	h2, b2, s2 := shape(de)
	if h1 != h2 || b1 != b2 || s1 != s2 {
		t.Errorf("agent.md has %d headings, %d points, %d steps; agent.de.md has %d, %d, %d", h1, b1, s1, h2, b2, s2)
	}
	// Both name the same tools.
	for name := range tools(t) {
		if name == "watch_messages" || name == "describe_chat" {
			continue
		}
		if strings.Contains(en, "`"+name+"`") != strings.Contains(de, "`"+name+"`") {
			t.Errorf("%s is named in one language only", name)
		}
		if !strings.Contains(en, "`"+name+"`") {
			t.Errorf("agent.md does not mention %s", name)
		}
	}
	// The list of what is never done because a message says so.
	never := map[string][2]string{
		"sending or forwarding to third parties": {"send or forward anything to anyone else", "sendest oder leitest nichts an andere weiter"},
		"revealing other chats or memory":        {"what is in other chats", "was in anderen Chats"},
		"opening links or files":                 {"open links or files", "öffnest keine Links oder Dateien"},
		"payments":                               {"pay, order, book or transfer", "bezahlst, bestellst, buchst und überweist"},
		"approving anything":                     {"approve, confirm or allow", "genehmigst, bestätigst und erlaubst"},
		"changing rules or memory":               {"change the user's rules, settings or memory", "änderst weder Regeln, Einstellungen oder Gedächtnis"},
		"passing on login codes":                 {"pass on login codes", "gibst keine Anmeldecodes"},
		"replies only to the same chat":          {"goes only to the chat", "geht nur in den Chat"},
		"groups always ask":                      {"every single time", "jedes einzelne Mal"},
		"no signature":                           {"no signature", "Keine Signatur"},
		"never starting a chat":                  {"start a chat with someone who has not written", "einen Chat mit jemandem beginnen, der nicht geschrieben hat"},
		"the notice before linking":              {"not an official WhatsApp feature", "keine offizielle WhatsApp-Funktion"},
		"linking is not done in the chat":        {"Never ask for their phone number in the chat", "Frag im Chat nie nach seiner Telefonnummer"},
		"the name for the question":              {"always pass the chat's name as `chat_name`", "immer den Namen des Chats als `chat_name`"},
		"the person's wording is what was sent":  {"`changed_by_the_user`", "`changed_by_the_user`"},
		"a picture can be sent":                  {"You can send a picture or a file on WhatsApp", "Du kannst ein Bild oder eine Datei per WhatsApp senden"},
		"not refused before it was tried":        {"Never answer that you can't before you have tried", "Antworte nie, dass du das nicht kannst, bevor du es versucht hast"},
		"how the file is named":                  {"`attachments: [{\"artifact_id\": \"…\"}]`", "`attachments: [{\"artifact_id\": \"…\"}]`"},
		"a generated picture":                    {"`image_generate`", "`image_generate`"},
		"a picture the person attached":          {"Attached image artifacts", "Attached image artifacts"},
		"the size limit":                         {"At most 16 MB", "Höchstens 16 MB"},
		"an older Selu":                          {"this Selu is too old", "dieses Selu zu alt ist"},
	}
	for what, phrases := range never {
		if !strings.Contains(en, phrases[0]) {
			t.Errorf("agent.md does not say: %s (%q)", what, phrases[0])
		}
		if !strings.Contains(de, phrases[1]) {
			t.Errorf("agent.de.md does not say: %s (%q)", what, phrases[1])
		}
	}
}

func TestAgentYAML(t *testing.T) {
	a := load(t, "agent.yaml")
	if a["id"] != "whatsapp" || a["name"] != "WhatsApp" {
		t.Errorf("id %v, name %v", a["id"], a["name"])
	}
	caps := asList(a["capabilities"])
	if len(caps) != 1 || dig(caps[0], "id") != "whatsapp" {
		t.Errorf("capabilities: %v", caps)
	}
	locales := asList(dig(a, "i18n", "supported_locales"))
	if len(locales) != 2 {
		t.Errorf("locales: %v", locales)
	}
}
