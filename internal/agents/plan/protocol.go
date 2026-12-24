// Package plan owns the model-to-display protocol for a reviewable final plan.
package plan

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	proposalOpenTag  = "<proposed_plan>"
	proposalCloseTag = "</proposed_plan>"
	proposalEvent    = "proposed_plan"
	ToolEventID      = "plan_protocol_tool"
)

type Event struct {
	Type string
	Data map[string]any
}

type Metadata struct {
	AgentKind, RunID, AgentName, RootAgentName string
	RunPath                                    []string
	SubAgent                                   bool
	SubAgentSessionID, SubAgentType            string
}

func (m Metadata) appendTo(data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	for k, v := range map[string]string{
		"agent_name": m.AgentName, "agent_kind": m.AgentKind, "run_id": m.RunID,
		"root_agent_name": m.RootAgentName, "subagent_session_id": m.SubAgentSessionID, "subagent_type": m.SubAgentType,
	} {
		if v != "" {
			data[k] = v
		}
	}
	if len(m.RunPath) > 0 {
		data["run_path"] = append([]string(nil), m.RunPath...)
	}
	data["subagent"] = m.SubAgent
	return data
}

type Parser struct {
	emit                       func(Event)
	meta                       Metadata
	buffer, blockBuffer        strings.Builder
	inProposal                 bool
	blockID                    string
	blockSeq, successfulBlocks int
}

func NewParser(meta Metadata, emit func(Event)) *Parser {
	if emit == nil {
		emit = func(Event) {}
	}
	return &Parser{emit: emit, meta: meta}
}

func (p *Parser) Push(content string) string {
	if p == nil || content == "" {
		return content
	}
	p.buffer.WriteString(content)
	return p.drain(false)
}

func (p *Parser) Flush() string {
	if p == nil {
		return ""
	}
	return p.drain(true)
}

func (p *Parser) HasSuccessfulBlock() bool { return p != nil && p.successfulBlocks > 0 }
func (p *Parser) NoteSuccessfulBlock() {
	if p != nil {
		p.successfulBlocks++
	}
}

func (p *Parser) drain(flush bool) string {
	var visible strings.Builder
	for {
		buf := p.buffer.String()
		if buf == "" {
			if flush && p.inProposal {
				p.emitPlanBlock("error", "")
				visible.WriteString(proposalOpenTag + p.blockBuffer.String())
				p.resetBlock()
			}
			return visible.String()
		}
		tag, dst := proposalOpenTag, &visible
		if p.inProposal {
			tag, dst = proposalCloseTag, &p.blockBuffer
		}
		if idx := strings.Index(buf, tag); idx >= 0 {
			dst.WriteString(buf[:idx])
			p.buffer.Reset()
			p.buffer.WriteString(buf[idx+len(tag):])
			if p.inProposal {
				p.emitPlanBlock("success", strings.TrimSpace(p.blockBuffer.String()))
				p.resetBlock()
			} else {
				p.inProposal, p.blockSeq = true, p.blockSeq+1
				p.blockID = fmt.Sprintf("%s-%d", proposalEvent, p.blockSeq)
				p.emitPlanBlock("running", "")
			}
			continue
		}
		if flush {
			if p.inProposal {
				p.emitPlanBlock("error", "")
				visible.WriteString(proposalOpenTag + p.blockBuffer.String() + buf)
				p.resetBlock()
			} else {
				visible.WriteString(buf)
			}
			p.buffer.Reset()
			return visible.String()
		}
		retain := longestTagPrefixSuffix(buf, tag)
		if len(buf) > retain {
			dst.WriteString(buf[:len(buf)-retain])
			p.buffer.Reset()
			p.buffer.WriteString(buf[len(buf)-retain:])
		}
		return visible.String()
	}
}

func (p *Parser) resetBlock() {
	p.inProposal, p.blockID = false, ""
	p.blockBuffer.Reset()
}

func (p *Parser) emitPlanBlock(status, content string) {
	if p == nil || !p.inProposal {
		return
	}
	if status == "success" {
		p.successfulBlocks++
	}
	data := map[string]any{"id": p.blockID, "status": status}
	if content != "" {
		data["content"] = content
	}
	p.emit(Event{Type: proposalEvent, Data: p.meta.appendTo(data)})
}

func longestTagPrefixSuffix(content, tag string) int {
	for n := min(len(tag)-1, len(content)); n > 0; n-- {
		if strings.HasSuffix(content, tag[:n]) {
			return n
		}
	}
	return 0
}

func IsToolName(name string) bool { return strings.TrimSpace(name) == proposalEvent }

func EmitToolRunning(name string, meta Metadata, emit func(Event)) bool {
	if emit == nil || !IsToolName(name) {
		return false
	}
	emit(Event{Type: proposalEvent, Data: meta.appendTo(map[string]any{"id": ToolEventID, "status": "running"})})
	return true
}

func EmitToolCall(name, args string, meta Metadata, emit func(Event)) (bool, bool) {
	if emit == nil || !IsToolName(name) {
		return false, false
	}
	content := strings.TrimSpace(extractProposedPlanToolContent(strings.TrimSpace(args)))
	if content == "" {
		EmitToolRunning(name, meta, emit)
		return true, false
	}
	emit(Event{Type: proposalEvent, Data: meta.appendTo(map[string]any{"id": ToolEventID, "status": "success", "content": content})})
	return true, true
}

func extractProposedPlanToolContent(args string) string {
	var payload map[string]any
	if args == "" || json.Unmarshal([]byte(args), &payload) != nil {
		return args
	}
	for _, k := range []string{"content", "plan", "markdown", "proposal", "summary"} {
		if v, ok := payload[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return args
}
