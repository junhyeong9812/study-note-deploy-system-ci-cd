package agent

// 배포 대상 runner(실습 채점 러너) — 바로 앞의 claude 와 같은 단일 컨테이너 서비스.
//
// 정한 계약:
//   - agent 는 서비스 이름 runner 의 설정을 읽는다: DEPLOY_DIR_RUNNER · DEPLOY_SVC_RUNNER(compose 서비스 runner) ·
//     DEPLOY_HEALTH_RUNNER(LAN 주소의 :17100/health) · DEPLOY_TEST_CONTEXT_RUNNER(없으면 ".").
//     DEPLOY_MODE_RUNNER 는 두지 않는다 — 단일 컨테이너 방식(테스트 → 빌드 → up -d → 헬스 200 → 성공), claude 와 같은 명령 차례.
//     이름은 정확히 runner — Runner · RUNNER · runner-app · runners · claude-runner 는 422 unknown_service.
//   - 러너는 통신 규약 2.1 의 서비스 목록 밖이고 앞에 nginx 가 없다 — 배포 헬스에 X-Caller-Service 를 싣지 않는다(요청 ID 는 싣는다).
//   - 실패의 끝부분 · 전체 출력의 가림이 이 서비스에도 걸린다 — 러너의 비밀값 줄 RUNNER_SECRET=… · RUNNER_SETTINGS_SECRET=… 도 가려진다.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/junhyeong9812/study-note-deploy-system-ci-cd/internal/shared"
)

const runnerHealthURL = "http://192.0.2.58:17100/health" // 문서용 주소 — 러너는 LAN 주소에 17100 을 연다

// 시험용 가짜 비밀값 — 16진수 · 토큰 꼴이 아니어서 이름(…SECRET)으로만 가려진다
var (
	runnerSecretValue         = "Wv7q" + strings.Repeat("Rk9z", 8)
	runnerSettingsSecretValue = "Pm4x" + strings.Repeat("Ty2u", 8)
)

func newRunnerAgent(t *testing.T, recorded *recordedCommands) *Agent {
	t.Setenv("DEPLOY_DIR_RUNNER", "/srv/runner")
	t.Setenv("DEPLOY_SVC_RUNNER", "runner")
	t.Setenv("DEPLOY_HEALTH_RUNNER", runnerHealthURL)
	return newPipelineAgent(t, recorded)
}

func runnerFailureOutput() string {
	return "loading env\nRUNNER_SECRET=" + runnerSecretValue + "\nRUNNER_SETTINGS_SECRET=" + runnerSettingsSecretValue + "\nFAILED tests/test_grading.py"
}

func requireRunnerSecretsMasked(t *testing.T, where, text string) {
	t.Helper()
	if strings.Contains(text, "Rk9z") || strings.Contains(text, "Ty2u") {
		t.Fatalf("%s 에 러너의 비밀값이 남았다:\n%s", where, text)
	}
}

func TestAgentLoadsRunnerDeploySettings(t *testing.T) {
	agent := newRunnerAgent(t, &recordedCommands{})
	if agent.directories["runner"] != "/srv/runner" || agent.composeServices["runner"] != "runner" ||
		agent.healthURLs["runner"] != runnerHealthURL || agent.modes["runner"] == modeBlueGreen || agent.testContext("runner") != "." {
		t.Fatalf("runner 의 배포 설정을 읽지 못했다: dir=%q svc=%q health=%q mode=%q test=%q",
			agent.directories["runner"], agent.composeServices["runner"], agent.healthURLs["runner"], agent.modes["runner"], agent.testContext("runner"))
	}
	for _, lookalike := range []string{"Runner", "RUNNER", "runner-app", "runners", "claude-runner"} {
		if recorder := postService(agent, "/agent/ci", lookalike); recorder.Code != 422 || !strings.Contains(recorder.Body.String(), "unknown_service") {
			t.Fatalf("%q 는 허용 목록 밖이다: %d %s", lookalike, recorder.Code, recorder.Body.String())
		}
	}
}

func TestAgentReadsRunnerTestContextWhenSet(t *testing.T) {
	t.Setenv("DEPLOY_TEST_CONTEXT_RUNNER", "grader")
	agent := newRunnerAgent(t, &recordedCommands{})
	if agent.testContext("runner") != "grader" {
		t.Fatalf("DEPLOY_TEST_CONTEXT_RUNNER 를 읽지 않았다: %q", agent.testContext("runner"))
	}
}

func TestRunnerIntegrationRunsTestThenBuildsImage(t *testing.T) {
	recorded := &recordedCommands{runningImage: "runner-app:" + runningSha} // compose 서비스는 runner, 이미지는 runner-app
	recorder := postService(newRunnerAgent(t, recorded), "/agent/ci", "runner")
	if recorder.Code != 200 {
		t.Fatalf("CI 성공이어야 한다: %d %s", recorder.Code, recorder.Body.String())
	}
	want := []string{
		"git -C /srv/runner rev-parse HEAD",
		"docker compose ps -q runner",
		"docker inspect --format {{.Config.Image}} container-1",
		"git -C /srv/runner fetch --depth=50 origin main",
		"git -C /srv/runner reset --hard " + requestSha,
		"docker build --target test .",
		"docker compose build runner",
	}
	if strings.Join(recorded.lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("runner 의 CI 명령이 다르다:\n%s", strings.Join(recorded.lines, "\n"))
	}
}

func TestRunnerDeliveryReplacesSingleContainerAndChecksHealthOn17100(t *testing.T) {
	recorded := &recordedCommands{runningImage: "runner-app:" + requestSha, imageListing: strings.Join([]string{
		"2026-12-04 16:00:00 +0900 KST\t" + requestSha,
		"2026-12-04 15:00:00 +0900 KST\taaaaaaa5", "2026-12-04 14:00:00 +0900 KST\taaaaaaa4", "2026-12-04 13:00:00 +0900 KST\taaaaaaa3",
		"2026-12-04 12:00:00 +0900 KST\taaaaaaa2", "2026-12-04 11:00:00 +0900 KST\taaaaaaa1",
	}, "\n")}
	agent := newRunnerAgent(t, recorded)
	checked := []string{}
	agent.waitHealthy = func(healthURL string, _ time.Duration) error { checked = append(checked, healthURL); return nil }
	recorder := postService(agent, "/agent/cd", "runner")
	if recorder.Code != 200 {
		t.Fatalf("CD 성공이어야 한다: %d %s", recorder.Code, recorder.Body.String())
	}
	if recorded.lines[0] != "docker compose up -d --no-build --no-deps runner" || !strings.Contains(strings.Join(recorded.environments[0], " "), "IMAGE_TAG="+requestSha) {
		t.Fatalf("단일 컨테이너 교체가 아니다: %s %v", recorded.lines[0], recorded.environments[0])
	}
	if len(checked) != 1 || checked[0] != runnerHealthURL || !strings.HasSuffix(checked[0], ":17100/health") {
		t.Fatalf("헬스는 17100 의 /health 를 본다: %v", checked)
	}
	if recorded.has("upstream") || recorded.has("nginx") || recorded.has("runner-blue") {
		t.Fatalf("두 자리 방식의 명령이 섞였다:\n%s", strings.Join(recorded.lines, "\n"))
	}
	// 옛 이미지 정리는 서비스 이름(runner)이 아니라 도는 컨테이너의 이미지 이름(runner-app)으로 돈다
	if !recorded.has("docker images runner-app --format") || recorded.has("docker images runner --format") {
		t.Fatalf("이미지 목록은 도는 컨테이너의 이미지 이름 runner-app 으로 부른다:\n%s", strings.Join(recorded.lines, "\n"))
	}
	if !recorded.has("docker rmi runner-app:aaaaaaa1") || recorded.has("docker rmi runner:") {
		t.Fatalf("성공 뒤 오래된 판 이미지를 runner-app 이름으로 지운다(최근 5개):\n%s", strings.Join(recorded.lines, "\n"))
	}
}

// 러너는 규약 2.1 의 서비스가 아니고 앞에 nginx 가 없다 — 그 배포 헬스에는 X-Caller-Service 를 싣지 않는다(요청 ID 는 그대로).
// 같은 에이전트의 llm 헬스에는 ci-agent 가 실린다(대조 — 머리글을 통째로 빼 버린 것이 아님을 본다).
func TestRunnerDeliveryHealthCarriesRequestIDWithoutCallerService(t *testing.T) {
	misleadingAgentSettings(t)
	llmHealth, claudeHealth, runnerHealth := newCallerRecorder(t), newCallerRecorder(t), newCallerRecorder(t)
	t.Setenv("DEPLOY_DIR_RUNNER", "/srv/runner")
	t.Setenv("DEPLOY_SVC_RUNNER", "runner")
	t.Setenv("DEPLOY_HEALTH_RUNNER", runnerHealth.server.URL+"/health")
	agent, _ := newDefaultSeamAgent(t, llmHealth.server.URL+"/health", claudeHealth.server.URL+"/health")
	mux := http.NewServeMux()
	agent.Register(mux)
	handler := shared.TrackRequests(agent.logger, mux)
	for _, service := range []string{"runner", "llm"} {
		recorder := httptest.NewRecorder()
		func() {
			defer failOnPanic(t)
			handler.ServeHTTP(recorder, stageRequest(service, "ci-master"))
		}()
		if recorder.Code != 200 {
			t.Fatalf("%s: CD 성공이어야 한다: %d %s", service, recorder.Code, recorder.Body.String())
		}
	}
	runnerReceived := runnerHealth.headers()
	if len(runnerReceived) != 1 {
		t.Fatalf("runner 헬스 호출 %d번 (기대 1)", len(runnerReceived))
	}
	if values := runnerReceived[0].Values(callerServiceHeader); len(values) != 0 {
		t.Fatalf("규약 밖의 러너에 X-Caller-Service 를 실었다: %q", values)
	}
	if values := runnerReceived[0].Values(shared.RequestIDHeader); len(values) != 1 || len(values[0]) != 32 {
		t.Fatalf("러너의 헬스에도 요청 ID 는 그대로 실린다: %q", values)
	}
	llmReceived := llmHealth.headers()
	if len(llmReceived) != 1 {
		t.Fatalf("llm 헬스 호출 %d번 (기대 1)", len(llmReceived))
	}
	requireCallerAgent(t, "llm 헬스(대조)", llmReceived[0])
}

// 가림 규칙 자체 — 이름이 SECRET 으로 끝나는 칸이라 지금의 규칙(secret_field)이 이미 가린다. 그 사실을 지킨다.
func TestRedactionMasksRunnerSecretLines(t *testing.T) {
	masked := shared.CaptureOutput(runnerFailureOutput())
	requireRunnerSecretsMasked(t, "가린 글", masked.Text)
	for _, name := range []string{"RUNNER_SECRET=[가림:", "RUNNER_SETTINGS_SECRET=[가림:"} {
		if !strings.Contains(masked.Text, name) {
			t.Fatalf("비밀값 줄은 이름을 남기고 값을 가린다(%s): %s", name, masked.Text)
		}
	}
	if !strings.Contains(masked.Text, "FAILED tests/test_grading.py") {
		t.Fatalf("비밀값이 아닌 줄은 남는다: %s", masked.Text)
	}
}

// 러너의 CI 실패 — 실패 봉투(detail · output)와 agent 로그 모두에서 러너의 비밀값 줄이 가려진다.
func TestRunnerFailureOutputMasksSecretLines(t *testing.T) {
	failing := &scriptedCommands{
		outputs:  map[string]string{"--target test": runnerFailureOutput()},
		failures: map[string]bool{"--target test": true},
	}
	agent := newRunnerAgent(t, &recordedCommands{})
	agent.run = failing.run
	var recorder *httptest.ResponseRecorder
	logged := captureStandardOutput(t, func() {
		mux := http.NewServeMux()
		agent.Register(mux)
		request := httptest.NewRequest("POST", "/agent/ci", strings.NewReader(`{"service":"runner","commit_sha":"`+requestSha+`","request_id":"gh-runner-2"}`))
		request.Header.Set(shared.SecretHeader, "test-value")
		request.Header.Set(shared.FailureOutputHeader, shared.FailureOutputVersion)
		recorder = httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
	})
	if recorder.Code != 500 || !strings.Contains(recorder.Body.String(), `"code":"ci_test"`) {
		t.Fatalf("테스트 실패는 ci_test: %d %s", recorder.Code, recorder.Body.String())
	}
	for where, text := range map[string]string{"실패 봉투(detail · output)": recorder.Body.String(), "agent 로그": logged} {
		requireRunnerSecretsMasked(t, where, text)
	}
	for _, name := range []string{"RUNNER_SECRET=[가림:", "RUNNER_SETTINGS_SECRET=[가림:"} {
		if !strings.Contains(recorder.Body.String(), name) {
			t.Fatalf("비밀값 줄은 이름을 남기고 값을 가린다(%s): %s", name, recorder.Body.String())
		}
	}
}
