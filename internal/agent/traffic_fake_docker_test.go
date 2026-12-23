package agent

// 가짜 도커의 /logs 가 실제 도커처럼 since · until 로 줄을 고르는지 — 기준: requirement-spec.md(traffic-time-reversal) 불변식 6 ·
// moby daemon/logger/loggerutils/logfile.go 의 forwarder.Do(v28.5.2 · docker-v29.1.3 같음).
//
// 정한 계약:
//   - since 보다 이른 줄은 건너뛰고, since 이상인 첫 줄부터 준다(since 와 같은 시각의 줄을 포함).
//   - 그 뒤로는 since 로 거르지 않는다 — since 보다 이른 시각의 줄(시각이 거꾸로 간 줄)도 파일의 차례대로 준다.
//   - until 보다 늦은 줄을 만나면 거기서 멈춘다 — 그 뒤에 until 안의 줄이 있어도 주지 않는다(until 과 같은 시각의 줄은 준다).

import (
	"bufio"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// fakeDockerFrameTimes — 가짜 도커의 /logs 응답에서 프레임마다 (시각, 내용)을 읽는다.
func fakeDockerFrameTimes(t *testing.T, docker *fakeLogDocker, name string, since, until int64) []string {
	t.Helper()
	address := docker.server.URL + "/containers/" + trafficContainerID(name, 0) + "/logs?stdout=1&stderr=0&timestamps=1&since=" +
		dockerSeconds(since) + "&until=" + dockerSeconds(until)
	response, err := http.Get(address)
	if err != nil {
		t.Fatalf("가짜 도커를 부르지 못했다: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("가짜 도커의 상태: %d", response.StatusCode)
	}
	reader := bufio.NewReader(response.Body)
	var frames []string
	for {
		header := make([]byte, 8)
		if _, err := io.ReadFull(reader, header); err != nil {
			if err == io.EOF {
				return frames
			}
			t.Fatalf("프레임 머리: %v", err)
		}
		payload := make([]byte, binary.BigEndian.Uint32(header[4:]))
		if _, err := io.ReadFull(reader, payload); err != nil {
			t.Fatalf("프레임 내용: %v", err)
		}
		frames = append(frames, strings.TrimSuffix(string(payload), "\n"))
	}
}

func TestFakeDockerStopsFilteringBySinceAfterTheFirstLineAtOrAfterSince(t *testing.T) {
	defer failOnPanic(t)
	docker := newFakeLogDocker(t)
	docker.add(nginx)
	second := func(offset int) int64 { return trafficWallStart.Add(time.Duration(offset) * time.Second).UnixNano() }
	docker.writeRaw(nginx, second(8), "before-since\n")   // since 앞 — 건너뛴다
	docker.writeRaw(nginx, second(10), "at-since\n")      // since 와 같다 — 첫 줄
	docker.writeRaw(nginx, second(1), "went-backwards\n") // since 보다 이르지만 첫 줄 뒤 — 준다
	docker.writeRaw(nginx, second(15), "inside\n")
	frames := fakeDockerFrameTimes(t, docker, nginx, second(10), second(20))
	want := []string{
		dockerTimestamp(second(10)) + " at-since",
		dockerTimestamp(second(1)) + " went-backwards",
		dockerTimestamp(second(15)) + " inside",
	}
	if strings.Join(frames, "|") != strings.Join(want, "|") {
		t.Fatalf("since 이상인 첫 줄 뒤로는 since 로 거르지 않는다:\n%v\n기대 %v", frames, want)
	}
}

func TestFakeDockerStopsAtTheFirstLineAfterUntil(t *testing.T) {
	defer failOnPanic(t)
	docker := newFakeLogDocker(t)
	docker.add(nginx)
	second := func(offset int) int64 { return trafficWallStart.Add(time.Duration(offset) * time.Second).UnixNano() }
	docker.writeRaw(nginx, second(10), "first\n")
	docker.writeRaw(nginx, second(20), "at-until\n")              // until 과 같다 — 준다
	docker.writeRaw(nginx, second(20)+1, "after-until\n")         // until 보다 1나노초 늦다 — 여기서 멈춘다
	docker.writeRaw(nginx, second(12), "inside-but-after-stop\n") // until 안이지만 멈춘 뒤 — 주지 않는다
	frames := fakeDockerFrameTimes(t, docker, nginx, second(10), second(20))
	want := []string{
		dockerTimestamp(second(10)) + " first",
		dockerTimestamp(second(20)) + " at-until",
	}
	if strings.Join(frames, "|") != strings.Join(want, "|") {
		t.Fatalf("until 보다 늦은 줄을 만나면 거기서 멈춘다:\n%v\n기대 %v", frames, want)
	}
}

func TestFakeDockerGivesNothingWhenEveryLineIsBeforeSince(t *testing.T) {
	defer failOnPanic(t)
	docker := newFakeLogDocker(t)
	docker.add(nginx)
	second := func(offset int) int64 { return trafficWallStart.Add(time.Duration(offset) * time.Second).UnixNano() }
	docker.writeRaw(nginx, second(3), "old\n")
	docker.writeRaw(nginx, second(5), "older-than-since\n")
	if frames := fakeDockerFrameTimes(t, docker, nginx, second(10), second(20)); len(frames) != 0 {
		t.Fatalf("since 이상인 줄이 없으면 빈 응답: %v", frames)
	}
}

func TestFakeDockerGivesNothingWhenTheFirstLineAtOrAfterSinceIsAfterUntil(t *testing.T) {
	defer failOnPanic(t)
	docker := newFakeLogDocker(t)
	docker.add(nginx)
	second := func(offset int) int64 { return trafficWallStart.Add(time.Duration(offset) * time.Second).UnixNano() }
	docker.writeRaw(nginx, second(5), "before-since\n")
	docker.writeRaw(nginx, second(9*3600), "future\n") // 시계가 앞서 있던 동안 쓴 줄 — 첫 줄이 until 뒤
	docker.writeRaw(nginx, second(15), "corrected\n")  // until 안이지만 멈춘 뒤
	if frames := fakeDockerFrameTimes(t, docker, nginx, second(10), second(20)); len(frames) != 0 {
		t.Fatalf("since 이상인 첫 줄이 until 뒤면 빈 응답: %v", frames)
	}
}

func TestFakeDockerJudgesSinceAndUntilByStderrLinesToo(t *testing.T) {
	defer failOnPanic(t)
	docker := newFakeLogDocker(t)
	docker.add(nginx)
	second := func(offset int) int64 { return trafficWallStart.Add(time.Duration(offset) * time.Second).UnixNano() }
	docker.writeStderr(nginx, second(12), "stderr-opens-since\n") // since 이상인 첫 줄 — 보이지 않는다
	docker.writeRaw(nginx, second(8), "before-since\n")           // since 앞이지만 첫 줄 뒤 — 준다
	docker.writeStderr(nginx, second(30), "stderr-after-until\n") // 여기서 멈춘다 — 보이지 않는다
	docker.writeRaw(nginx, second(15), "after-stop\n")
	frames := fakeDockerFrameTimes(t, docker, nginx, second(10), second(20))
	if want := dockerTimestamp(second(8)) + " before-since"; strings.Join(frames, "|") != want {
		t.Fatalf("since · until 은 표준 오류의 줄로도 판정하고 응답에는 표준 출력만: %v, 기대 %s", frames, want)
	}
}
