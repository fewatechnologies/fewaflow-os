package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// fw agent is deliberately provider-neutral. It is the terminal equivalent
// of the agent API for runners that do not want to construct curl requests.
// It talks directly to the local store, like `fw task start`, so it remains
// useful when the dashboard's reverse proxy is unavailable.
func fwAgent(args []string) int {
	if len(args) == 0 {
		printAgentUsage()
		return 64
	}
	switch args[0] {
	case "register":
		in, ok := parseAgentRegisterArgs(args[1:])
		if !ok {
			printAgentUsage()
			return 64
		}
		return fwAgentRegister(in)
	case "report":
		in, ok := parseAgentReportArgs(args[1:])
		if !ok {
			printAgentUsage()
			return 64
		}
		return fwAgentReport(in)
	default:
		printAgentUsage()
		return 64
	}
}

func printAgentUsage() {
	fmt.Fprintln(os.Stderr, "usage: fw agent register --task <task-id> --name <name> --role <role> [--sid <run-id>] [--provider <provider>] [--model <model>]")
	fmt.Fprintln(os.Stderr, "       fw agent report <agent-id> <summary> [--branch <branch>]")
}

type agentRegisterArgs struct {
	taskID                           int64
	sid, name, role, provider, model string
}

type agentReportArgs struct {
	agentID         int64
	summary, branch string
}

func parseAgentRegisterArgs(args []string) (agentRegisterArgs, bool) {
	var out agentRegisterArgs
	for i := 0; i < len(args); i += 2 {
		if i+1 >= len(args) {
			return agentRegisterArgs{}, false
		}
		key, value := args[i], strings.TrimSpace(args[i+1])
		switch key {
		case "--task":
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				return agentRegisterArgs{}, false
			}
			out.taskID = id
		case "--sid":
			out.sid = value
		case "--name":
			out.name = value
		case "--role":
			out.role = value
		case "--provider":
			out.provider = strings.ToLower(value)
		case "--model":
			out.model = value
		default:
			return agentRegisterArgs{}, false
		}
	}
	if out.taskID == 0 || out.name == "" || out.role == "" || len(out.provider) > 64 || len(out.model) > 128 {
		return agentRegisterArgs{}, false
	}
	return out, true
}

func parseAgentReportArgs(args []string) (agentReportArgs, bool) {
	if len(args) < 2 {
		return agentReportArgs{}, false
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return agentReportArgs{}, false
	}
	out := agentReportArgs{agentID: id, summary: strings.TrimSpace(args[1])}
	for i := 2; i < len(args); i += 2 {
		if i+1 >= len(args) || args[i] != "--branch" {
			return agentReportArgs{}, false
		}
		out.branch = strings.TrimSpace(args[i+1])
	}
	if len(out.summary) > 280 || len(out.branch) > 255 {
		return agentReportArgs{}, false
	}
	return out, true
}

func fwAgentRegister(in agentRegisterArgs) int {
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw agent register: %v\n", err)
		return 1
	}
	defer s.Close()
	id, err := s.RegisterAgentWithMetadata(store.AgentRegistration{
		TaskID: in.taskID, SID: in.sid, Name: in.name, Role: in.role, Provider: in.provider, Model: in.model,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw agent register: %v\n", err)
		return 1
	}
	provider := in.provider
	if provider == "" {
		provider = "unknown"
	}
	fmt.Printf("A-%d registered · %s · %s\n", id, in.name, provider)
	return 0
}

func fwAgentReport(in agentReportArgs) int {
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw agent report: %v\n", err)
		return 1
	}
	defer s.Close()
	if err := s.ReportAgentActivity(in.agentID, in.summary, in.branch); err != nil {
		fmt.Fprintf(os.Stderr, "fw agent report: %v\n", err)
		return 1
	}
	fmt.Printf("A-%d reported\n", in.agentID)
	return 0
}
