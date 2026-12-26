package config

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Settings are the values the management interface may change. The management page's own address, the database
// file and static folders are not among them: they stay as the file says.
type Settings struct {
	Host           string // server.host
	Port           int    // server.port
	ServicesHost   string // server.services_host
	LANServices    string // server.lan_services_host
	Keepalive      string // server.keepalive
	ShopServer     string // eemall_shopserver.server_addr
	ManagementPort int    // management.port
}

func (c *Config) Settings() Settings {
	return Settings{
		Host:           c.Server.Host,
		Port:           c.Server.Port,
		ServicesHost:   c.Server.ServicesUrl,
		LANServices:    c.Server.LANServicesHost,
		Keepalive:      c.Server.Keepalive,
		ShopServer:     c.EemallShopServer.ServerAddress,
		ManagementPort: c.Management.Port,
	}
}

func (c *Config) apply(s Settings) {
	c.Server.Host = s.Host
	c.Server.Port = s.Port
	c.Server.ServicesUrl = s.ServicesHost
	c.Server.LANServicesHost = s.LANServices
	c.Server.Keepalive = s.Keepalive
	c.EemallShopServer.ServerAddress = s.ShopServer
	c.Management.Port = s.ManagementPort
}

// Changed returns the configuration keys whose values differ between s and t.
func (s Settings) Changed(t Settings) []string {
	var keys []string
	if s.Host != t.Host {
		keys = append(keys, "server.host")
	}
	if s.Port != t.Port {
		keys = append(keys, "server.port")
	}
	if s.ServicesHost != t.ServicesHost {
		keys = append(keys, "server.services_host")
	}
	if s.LANServices != t.LANServices {
		keys = append(keys, "server.lan_services_host")
	}
	if s.Keepalive != t.Keepalive {
		keys = append(keys, "server.keepalive")
	}
	if s.ShopServer != t.ShopServer {
		keys = append(keys, "eemall_shopserver.server_addr")
	}
	if s.ManagementPort != t.ManagementPort {
		keys = append(keys, "management.port")
	}
	return keys
}

// Edit returns the configuration file's contents with the values in s. Only the values that change are rewritten, in
// place on their lines; every other byte of the file, comments included, stays as it was. A key the file lacks is
// added at the end of its section, or with a new section at the end of the file, unless its new value is empty.
//
// The result is decoded again and must equal the old configuration with s applied, or Edit fails: a file laid out
// in a way this cannot edit (flow style, values over several lines) is refused rather than changed wrongly.
func Edit(data []byte, s Settings) ([]byte, error) {
	old, err := Parse(data)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode ||
		doc.Content[0].Style&yaml.FlowStyle != 0 {
		return nil, errors.New("the file is not a YAML mapping in block style")
	}
	root := doc.Content[0]

	newline := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	inserts := map[int][]string{} // new lines to put after line index i
	var appended []string

	current := old.Settings()
	edits := []struct {
		section, key string
		value        string
		changed      bool
		number       bool
	}{
		{"server", "host", s.Host, s.Host != current.Host, false},
		{"server", "port", strconv.Itoa(s.Port), s.Port != current.Port, true},
		{"server", "services_host", s.ServicesHost, s.ServicesHost != current.ServicesHost, false},
		{"server", "lan_services_host", s.LANServices, s.LANServices != current.LANServices, false},
		{"server", "keepalive", s.Keepalive, s.Keepalive != current.Keepalive, false},
		{"eemall_shopserver", "server_addr", s.ShopServer, s.ShopServer != current.ShopServer, false},
		{"management", "port", strconv.Itoa(s.ManagementPort), s.ManagementPort != current.ManagementPort, true},
	}
	for _, e := range edits {
		if !e.changed {
			continue
		}
		token := e.value
		if !e.number {
			// Quoted, as in the default file, so that no text is read as another type or as YAML syntax. Go's quoting
			// of printable text is valid YAML double-quoted style.
			token = strconv.Quote(e.value)
		}

		section := lookup(root, e.section)
		if section == nil || section.Kind == yaml.ScalarNode && section.Tag == "!!null" {
			if section != nil {
				return nil, fmt.Errorf("%s is empty; add its keys by hand", e.section)
			}
			appended = append(appended, e.section+":"+newline+"  "+e.key+": "+token+newline)
			continue
		}
		if section.Kind != yaml.MappingNode || section.Style&yaml.FlowStyle != 0 {
			return nil, fmt.Errorf("%s is not a section in block style", e.section)
		}

		value := lookup(section, e.key)
		if value == nil {
			if len(section.Content) == 0 {
				return nil, fmt.Errorf("%s is empty; add its keys by hand", e.section)
			}
			indent := strings.Repeat(" ", section.Content[0].Column-1)
			last := lastLine(section) - 1
			inserts[last] = append(inserts[last], indent+e.key+": "+token+newline)
			continue
		}
		if value.Kind != yaml.ScalarNode || value.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 ||
			strings.Contains(value.Value, "\n") {
			return nil, fmt.Errorf("%s.%s is not a value on one line", e.section, e.key)
		}
		i := value.Line - 1
		edited, err := replaceScalar(lines[i], value.Column, token)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", e.section, e.key, err)
		}
		lines[i] = edited
	}

	var out strings.Builder
	for i, l := range lines {
		out.WriteString(l)
		if ins := inserts[i]; len(ins) > 0 {
			if !strings.HasSuffix(l, "\n") {
				out.WriteString(newline)
			}
			for _, n := range ins {
				out.WriteString(n)
			}
		}
	}
	if len(appended) > 0 {
		text := out.String()
		if text != "" && !strings.HasSuffix(text, "\n") {
			out.WriteString(newline)
		}
		sort.Strings(appended)
		for _, a := range appended {
			out.WriteString(newline + a)
		}
	}
	result := []byte(out.String())

	got, err := Parse(result)
	if err != nil {
		return nil, fmt.Errorf("the edited file does not decode: %w", err)
	}
	want := *old
	want.apply(s)
	if !reflect.DeepEqual(*got, want) {
		return nil, errors.New("the file is laid out in a way that cannot be edited safely; edit it by hand")
	}
	return result, nil
}

// lookup returns the value of key in a mapping node, or nil.
func lookup(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// lastLine returns the last line number of n and everything in it.
func lastLine(n *yaml.Node) int {
	last := n.Line
	for _, c := range n.Content {
		last = max(last, lastLine(c))
	}
	return last
}

// replaceScalar replaces the scalar that starts at character column (1-based) of line with token, keeping what
// follows it, such as a comment, and the line ending.
func replaceScalar(line string, column int, token string) (string, error) {
	start := 0
	for c := 1; c < column; c++ {
		if start >= len(line) {
			return "", errors.New("value not found on its line")
		}
		_, size := utf8.DecodeRuneInString(line[start:])
		start += size
	}
	body := strings.TrimRight(line, "\r\n")
	if start > len(body) {
		return "", errors.New("value not found on its line")
	}

	end := -1
	switch {
	case strings.HasPrefix(body[start:], `"`):
		for i := start + 1; i < len(body); i++ {
			if body[i] == '\\' {
				i++
			} else if body[i] == '"' {
				end = i + 1
				break
			}
		}
	case strings.HasPrefix(body[start:], `'`):
		for i := start + 1; i < len(body); i++ {
			if body[i] == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				end = i + 1
				break
			}
		}
	default:
		end = len(body)
		if i := strings.Index(body[start:], " #"); i >= 0 {
			end = start + i
		}
		end = start + len(strings.TrimRight(body[start:end], " \t"))
	}
	if end < 0 {
		return "", errors.New("unterminated quoted value")
	}
	return line[:start] + token + line[end:], nil
}
