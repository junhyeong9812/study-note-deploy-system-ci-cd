package master

// 배포 대상 runner(실습 채점 러너) — 바로 앞의 claude 와 같은 단일 컨테이너 서비스.
//
// 정한 계약:
//   - master 의 서비스 허용 목록에 runner 가 든다 — AGENT_URL_RUNNER 가 있으면 POST /deploy 의 {"service":"runner"} 를 받고
//     그 agent 에 CI 다음 CD 를 부른다. 이름은 정확히 runner — Runner · RUNNER · runner-app · runners · claude-runner 는 422 unknown_service.
//     AGENT_URL_RUNNER 가 없으면 지금처럼 거절한다(서비스 → agent 의 대응은 설정이다).
//   - 조회(GET /status 의 services · history, GET /deploys?service=runner, GET /deploys/{id})에 "service":"runner" 로 남는다.
//   - 실패하면 이력 · 알림 · 로그의 끝부분에서 러너의 비밀값 줄 RUNNER_SECRET=… · RUNNER_SETTINGS_SECRET=… 이 가려진다.
//   - 설정 문서: .env.example 에 AGENT_URL_RUNNER · DEPLOY_DIR_RUNNER · DEPLOY_SVC_RUNNER(runner) · DEPLOY_HEALTH_RUNNER(LAN 주소의 :17100/health)가 있고
//     DEPLOY_MODE_RUNNER 는 없다. docker-compose.yml 의 agent 가 ${HOME}/study-note-deploy-system-runner 를 붙인다.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/junhyeong9812/study-note-deploy-system-ci-cd/internal/shared"
)

// runnerAgentServer — 받은 단계 요청의 서비스와 경로를 기록하고, 정해 두면 그 경로를 실패시키는 agent 대역.
type runnerAgentServer struct {
	mutex    sync.Mutex
	received []string
	failPath string
	failBody string
}

// newRunnerAgentServer — runner 의 agent 대역과 llm 의 agent 대역을 서로 다른 서버로 띄운다.
// 둘을 가르므로 runner 의 배포가 AGENT_URL_RUNNER 가 아닌 다른 서비스의 agent 로 가면 runner 쪽 기록이 비고 llm 쪽에 남는다.
// 설정하는 서비스는 runner · llm 둘뿐이다 — 조회 테스트가 상태의 서비스 목록을 "llm,runner" 로 본다.
func newRunnerAgentServer(t *testing.T) (runnerAgent *runnerAgentServer, llmAgent *runnerAgentServer) {
	runnerAgent, runnerURL := startRecordingAgentServer(t)
	llmAgent, llmURL := startRecordingAgentServer(t)
	t.Setenv("AGENT_URL_RUNNER", runnerURL)
	t.Setenv("AGENT_URL_LLM", llmURL)
	return runnerAgent, llmAgent
}

func startRecordingAgentServer(t *testing.T) (*runnerAgentServer, string) {
	agent := &runnerAgentServer{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Service string `json:"service"`
		}
		body, _ := io.ReadAll(request.Body)
		json.Unmarshal(body, &payload)
		agent.mutex.Lock()
		agent.received = append(agent.received, payload.Service+request.URL.Path)
		failPath, failBody := agent.failPath, agent.failBody
		agent.mutex.Unlock()
		if request.URL.Path == failPath {
			writer.WriteHeader(http.StatusInternalServerError)
			io.WriteString(writer, failBody)
			return
		}
		shared.WriteOK(writer, map[string]any{"took_ms": 1})
	}))
	t.Cleanup(server.Close)
	return agent, server.URL
}

func (agent *runnerAgentServer) called() string {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()
	return strings.Join(agent.received, ",")
}

func submitRunner(master *Master, requestID string) *httptest.ResponseRecorder {
	return call(master, "POST", "/deploy", `{"service":"runner","commit_sha":"`+workflowSha+`","request_id":"`+requestID+`"}`)
}

func TestRunnerSubmissionIsAcceptedAndDeployed(t *testing.T) {
	runnerAgent, llmAgent := newRunnerAgentServer(t)
	master := newTestMaster(t)
	requireExactResponse(t, submitRunner(master, "gh-r1-1"), http.StatusAccepted,
		`{"data":{"request_id":"gh-r1-1","service":"runner","state":"accepted"},"success":true}`)
	if deployment := waitSettled(t, master, "gh-r1-1"); deployment.State != StateSucceeded || deployment.Service != "runner" || deployment.CommitSha != workflowSha {
		t.Fatalf("runner 의 배포가 성공으로 끝나야 한다: %+v", deployment)
	}
	if runnerAgent.called() != "runner/agent/ci,runner/agent/cd" {
		t.Fatalf("AGENT_URL_RUNNER 의 agent 에 CI 다음 CD 를 불러야 한다: %q", runnerAgent.called())
	}
	if llmAgent.called() != "" {
		t.Fatalf("runner 의 배포가 다른 서비스(llm)의 agent 에 닿았다: %q", llmAgent.called())
	}
}

// 정확한 이름 runner 는 받고(대조), 닮은 이름은 받지 않는다.
func TestRunnerLookalikesAreRejected(t *testing.T) {
	newRunnerAgentServer(t)
	master := newTestMaster(t)
	if recorder := submitRunner(master, "gh-r2-0"); recorder.Code != http.StatusAccepted {
		t.Fatalf("정확한 이름 runner 는 받는다: %d %s", recorder.Code, recorder.Body.String())
	}
	waitSettled(t, master, "gh-r2-0")
	for index, name := range []string{"Runner", "RUNNER", "runner-app", "runners", "claude-runner", "runner ", " runner"} {
		recorder := call(master, "POST", "/deploy", `{"service":"`+name+`","commit_sha":"`+workflowSha+`","request_id":"gh-r2-`+string(rune('a'+index))+`"}`)
		if recorder.Code != 422 || !strings.Contains(recorder.Body.String(), "unknown_service") {
			t.Fatalf("%q 는 허용 목록 밖이다: %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestRunnerIsRejectedWithoutAgentURL(t *testing.T) {
	t.Setenv("AGENT_URL_RUNNER", "")
	master := newTestMaster(t)
	if recorder := submitRunner(master, "gh-r3-1"); recorder.Code != 422 || !strings.Contains(recorder.Body.String(), "unknown_service") {
		t.Fatalf("agent 주소가 설정되지 않은 서비스는 지금처럼 거절한다: %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestRunnerAppearsInLookupsLikeOtherServices(t *testing.T) {
	newRunnerAgentServer(t)
	master := newTestMaster(t)
	call(master, "POST", "/deploy", `{"service":"llm","commit_sha":"`+workflowSha+`","request_id":"gh-r4-llm"}`)
	waitSettled(t, master, "gh-r4-llm")
	if recorder := submitRunner(master, "gh-r4-runner"); recorder.Code != http.StatusAccepted {
		t.Fatalf("runner 의 접수가 받아져야 조회를 볼 수 있다: %d %s", recorder.Code, recorder.Body.String())
	}
	waitSettled(t, master, "gh-r4-runner")

	var status struct {
		Data struct {
			Services []string                     `json:"services"`
			History  []map[string]json.RawMessage `json:"history"`
		} `json:"data"`
	}
	json.Unmarshal(call(master, "GET", "/status", "").Body.Bytes(), &status)
	sort.Strings(status.Data.Services)
	if strings.Join(status.Data.Services, ",") != "llm,runner" {
		t.Fatalf("상태의 서비스 목록에 runner 가 다른 서비스와 함께 나온다: %v", status.Data.Services)
	}
	if len(status.Data.History) != 2 || sortedKeys(status.Data.History[0]) != sortedKeys(status.Data.History[1]) ||
		string(status.Data.History[0]["service"]) != `"runner"` {
		t.Fatalf("상태의 이력에서 runner 의 줄이 다른 서비스와 같은 꼴이다: %v", status.Data.History)
	}
	listing := call(master, "GET", "/deploys?service=runner", "")
	if listing.Code != 200 || !strings.Contains(listing.Body.String(), `"request_id":"gh-r4-runner"`) || strings.Contains(listing.Body.String(), "gh-r4-llm") {
		t.Fatalf("서비스로 고른 이력에 runner 만 나온다: %s", listing.Body.String())
	}
	if single := call(master, "GET", "/deploys/gh-r4-runner", ""); single.Code != 200 || !strings.Contains(single.Body.String(), `"service":"runner"`) {
		t.Fatalf("단건 조회: %d %s", single.Code, single.Body.String())
	}
}

func TestRunnerFailedDeploymentMasksSecretLines(t *testing.T) {
	alerts := newAlertRecorder(t, http.StatusAccepted)
	agent, _ := newRunnerAgentServer(t)
	secretValue, settingsSecretValue := "Wv7q"+strings.Repeat("Rk9z", 8), "Pm4x"+strings.Repeat("Ty2u", 8) // 시험용 가짜 값
	agent.failPath = "/agent/ci"
	agent.failBody = failureBody("ci_test", "env RUNNER_SECRET="+secretValue+"\nRUNNER_SETTINGS_SECRET="+settingsSecretValue+"\nFAILED tests/test_grading.py")
	master := newTestMaster(t)
	var deployment Deployment
	var accepted *httptest.ResponseRecorder
	logged := captureMasterLog(t, func() { // 접수부터 붙잡는다 — 실패 줄이 붙잡기 전에 찍히지 않게
		accepted = submitRunner(master, "gh-r5-1")
		if accepted.Code == http.StatusAccepted {
			deployment = waitSettled(t, master, "gh-r5-1")
		}
	})
	if accepted.Code != http.StatusAccepted {
		t.Fatalf("runner 의 접수가 받아져야 실패의 가림을 볼 수 있다: %d %s", accepted.Code, accepted.Body.String())
	}
	if !strings.Contains(logged, "deploy failed runner") {
		t.Fatalf("붙잡은 로그에 실패 줄이 없다 — 로그의 가림을 보지 못한다:\n%s", logged)
	}
	if deployment.State != StateFailed || deployment.FailedStage != "ci_test" || !strings.HasSuffix(deployment.Detail, "FAILED tests/test_grading.py") {
		t.Fatalf("runner 의 테스트 실패는 ci_test 로 끝난다: %+v", deployment)
	}
	events := alerts.waitEventsOfKind("deploy_failed", 1, 2*time.Second)
	if len(events) != 1 || events[0]["title"] != "배포 실패 runner — 단계 ci_test" || events[0]["key"] != "deploy-failed:runner:"+workflowSha {
		t.Fatalf("runner 의 배포 실패 알림이 다른 서비스와 같은 꼴이다: %v", events)
	}
	for where, text := range map[string]string{"이력": deployment.Detail, "알림": events[0]["detail"], "로그": logged} {
		if strings.Contains(text, "Rk9z") || strings.Contains(text, "Ty2u") {
			t.Fatalf("%s 에 러너의 비밀값이 남았다:\n%s", where, text)
		}
	}
	for _, name := range []string{"RUNNER_SECRET=[가림:", "RUNNER_SETTINGS_SECRET=[가림:"} {
		if !strings.Contains(deployment.Detail, name) {
			t.Fatalf("비밀값 줄은 이름을 남기고 값을 가린다(%s): %q", name, deployment.Detail)
		}
	}
}

func TestEnvironmentExampleDescribesRunner(t *testing.T) {
	example := repositoryFile(t, ".env.example")
	value := func(name string) string {
		match := envLine(name).FindStringSubmatch(example)
		if match == nil {
			t.Fatalf(".env.example 에 %s 가 없다", name)
		}
		return strings.TrimSpace(match[1])
	}
	if agentURL := value("AGENT_URL_RUNNER"); agentURL == "" {
		t.Fatal("AGENT_URL_RUNNER 의 자리 표시가 비었다")
	}
	if directory := value("DEPLOY_DIR_RUNNER"); directory != "${HOME}/study-note-deploy-system-runner" {
		t.Fatalf("배포 폴더: %s", directory)
	}
	if service := value("DEPLOY_SVC_RUNNER"); service != "runner" {
		t.Fatalf("compose 서비스는 runner: %s", service)
	}
	health := value("DEPLOY_HEALTH_RUNNER")
	if !strings.HasSuffix(health, ":17100/health") || strings.Contains(health, "127.0.0.1") || strings.Contains(health, "localhost") {
		t.Fatalf("헬스는 LAN 주소의 17100 /health: %s", health)
	}
	if envLine("DEPLOY_MODE_RUNNER").MatchString(example) {
		t.Fatal("runner 는 단일 컨테이너 — DEPLOY_MODE_RUNNER 를 두지 않는다")
	}
}

func TestComposeMountsRunnerRepository(t *testing.T) {
	compose := nameSet(mountedRepository.FindAllStringSubmatch(repositoryFile(t, "docker-compose.yml"), -1), false)
	if !strings.Contains(","+strings.Join(compose, ",")+",", ",runner,") {
		t.Fatalf("agent 가 ${HOME}/study-note-deploy-system-runner 를 붙이지 않는다: %v", compose)
	}
}
