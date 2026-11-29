<div align="center">

# kubectl resize-status

**In-place 파드 리사이즈가 왜 반영되지 않았는지 보여주고, 요청하기 전에 미리 점검합니다.**

[![CI](https://github.com/spro1/kubectl-resize-status/actions/workflows/ci.yaml/badge.svg)](.github/workflows/ci.yaml)
[![Release](https://img.shields.io/github/v/release/spro1/kubectl-resize-status)](https://github.com/spro1/kubectl-resize-status/releases/latest)
[![Kubernetes](https://img.shields.io/badge/Kubernetes-tested%201.35%20%7C%201.36-326CE5?logo=kubernetes&logoColor=white)](docs/architecture.md#kubernetes-versions)
[![Read-only](https://img.shields.io/badge/cluster%20access-read--only-2ea44f)](#권한)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

[왜 필요한가](#왜-필요한가) ·
[설치](#설치) ·
[사용법](#사용법) ·
[판정](#판정) ·
[동작 방식](#동작-방식) ·
[문서](#문서) ·
[English](README.md)

<img src="docs/images/list.svg" alt="kubectl resize-status -A 출력: Infeasible 1건, Error 1건, Deferred 1건" width="100%">

</div>

---

## 왜 필요한가

In-place 파드 리사이즈는 Kubernetes v1.35에서 GA가 되었습니다. VPA(`InPlaceOrRecreate`)와
리사이즈 오퍼레이터가 이 기능을 쓰면서 "크기를 바꿨는데 반영이 안 됐다"는 질문이 흔해졌습니다.
그런데 직접 확인하려면 번거롭습니다.

- `kubectl get pods`에는 리사이즈 상태 컬럼이 없습니다.
- 상태가 파드 조건 두 개(`PodResizePending`, `PodResizeInProgress`)에 나뉘어 있습니다.
- 값이 세 군데에 있습니다. spec(원하는 값), `allocatedResources`(kubelet이 승인한 값),
  `containerStatuses[].resources`(실행 중인 컨테이너에 적용된 값)입니다.
- Deferred는 "지금 노드에 자리가 없다"는 뜻인데, 얼마가 부족하고 누가 차지하고 있는지는
  직접 더해봐야 합니다.
- 리사이즈가 통할지 미리 알려주는 것이 없습니다.

`resize-status`는 이것을 한 화면에 모아 이유를 계산하고, 아직 요청하지 않은 리사이즈의 결과를
예측합니다. 리사이즈를 실행하지 않으며 클러스터에 아무것도 설치하지 않습니다.

## 설치

Kubernetes v1.33 이상이 필요합니다(v1.35, v1.36에서 테스트).

[krew](https://krew.sigs.k8s.io/)로 설치합니다. 이 저장소가 직접
[인덱스](https://krew.sigs.k8s.io/docs/user-guide/custom-indexes/) 역할을 합니다
([`plugins/resize-status.yaml`](plugins/resize-status.yaml), 릴리스마다 갱신).

```sh
kubectl krew index add resize-status https://github.com/spro1/kubectl-resize-status.git
kubectl krew install resize-status/resize-status
kubectl resize-status --version
# 업그레이드: kubectl krew upgrade
```

<details>
<summary>krew 없이 설치</summary>

[최신 릴리스](https://github.com/spro1/kubectl-resize-status/releases/latest)에서 OS와 아키텍처에
맞는 아카이브를 받아 풀고 `kubectl-resize_status`를 `PATH`에 둡니다. 직접 빌드해도 됩니다.

```sh
go build -o kubectl-resize_status ./cmd/kubectl-resize_status
```
</details>

## 사용법

아래 이미지는 모두 kind v1.35 클러스터의 실제 출력입니다.

### 걸려 있는 리사이즈 목록

```sh
kubectl resize-status -A
```

리사이즈가 끝나지 않은 파드만, 값이 다른 항목마다 한 줄씩 보여줍니다. 걸린 것이 없으면
`No unfinished resizes found.`라고 답합니다.

| 플래그 | 뜻 |
|---|---|
| `-n`, `-A` | 네임스페이스 범위 |
| `--node NAME` | 특정 노드의 파드만 |
| `--reason deferred\|infeasible\|error` | 사유로 거르기 |
| `--older-than 10m` | 이 시간 이상 걸려 있는 것만 |
| `--all` | 걸려 있지 않은 파드도 포함 |
| `-o json\|yaml\|wide` | 출력 형식. `wide`는 승인된 값, 노드, kubelet 메시지를 추가 |
| `--exit-code` | 걸린 파드가 있으면 종료 코드 1 (스크립트와 CI용) |

| 상태 | 뜻 |
|---|---|
| `Pending` / `Deferred` | kubelet이 요청을 받았지만 지금 노드에 자리가 없음. 스스로 재시도함 |
| `Pending` / `Infeasible` | 이 노드에서는 영영 적용되지 않음 |
| `InProgress` | kubelet이 적용 중 |
| `Error` | kubelet이 시도했다가 실패. 예: 현재 사용량보다 낮은 메모리 limit |
| `NotObserved` | kubelet이 최신 spec을 아직 보지 못함 |

### 파드 하나 설명

```sh
kubectl resize-status explain api-7d9f-x2k -n shop
```

<img src="docs/images/explain.svg" alt="explain 출력: 원하는 값, 승인된 값, 적용된 값과 노드에 cpu 3개가 부족하다는 계산, 자리를 차지한 파드 목록" width="100%">

`Message`는 kubelet이 쓴 문구를 그대로 전달한 것입니다. `Why` 아래는 전부 이 플러그인의
추정이고, 그렇게 표시됩니다. 둘이 다르면 출력에 그 사실을 알리고 kubelet 판정을 우선합니다.

### Preflight: 요청 전 점검

```sh
kubectl resize-status preflight web-5b6c-q8r -n shop --cpu-request 3 --memory-limit 128Mi
kubectl resize-status preflight -f deployment.yaml
```

<img src="docs/images/preflight.svg" alt="preflight 출력: 노드에 cpu 2750m이 부족해 Deferred가 될 것이라는 예측" width="100%">

| 플래그 | 뜻 |
|---|---|
| `--cpu-request`, `--cpu-limit`, `--memory-request`, `--memory-limit` | 바꾸려는 값 |
| `-c NAME` | 대상 컨테이너. 컨테이너가 하나면 생략 가능 |
| `--pod-level` | 컨테이너 대신 Pod 수준 리소스(`spec.resources`)를 대상으로 함 |
| `-f MANIFEST` | Pod, Deployment, StatefulSet, DaemonSet, ReplicaSet 매니페스트를 지금 실행 중인 파드와 비교 |
| `--check-kubelet` | 노드의 kubelet 설정(CPU manager, Memory manager, swap)까지 확인. `nodes/proxy`의 `get` 권한 필요 |

메모리 limit을 줄이는 경우 Metrics API가 있으면 현재 사용량과 비교합니다. 판정이 ACCEPTED가
아니면 종료 코드 1로 끝나므로 PR 검증 단계에 쓸 수 있습니다.

### 오프라인 스냅샷

모든 명령에 `--from FILE`을 주면 클러스터 대신 스냅샷을 읽습니다. 클러스터에 직접 접근할 수
없을 때 씁니다.

```sh
kubectl get pods,nodes -A -o yaml > snapshot.yaml
kubectl resize-status --from snapshot.yaml
kubectl resize-status explain api-7d9f-x2k --from snapshot.yaml
```

## 판정

`preflight`가 내는 답과, 그대로 요청했을 때 실제로 일어나는 일입니다.

| 판정 | 뜻 | 종료 코드 |
|---|---|---|
| ACCEPTED | 리사이즈를 막는 것을 찾지 못함. 경고와 확인하지 못한 항목은 함께 표시 | 0 |
| DEFERRED | 지금 노드가 꽉 참. 자리가 나면 kubelet이 재시도 | 1 |
| REFUSED | API 서버는 받지만 kubelet이 적용하지 않음 (현재 사용량보다 낮은 메모리 limit) | 1 |
| INFEASIBLE | 이 노드에서는 불가능. 노드 allocatable 초과, 또는 static CPU/Memory manager와 Guaranteed 파드 | 1 |
| REJECTED | API 서버가 요청을 거절. QoS 클래스 변경, limit 제거, request가 limit 초과 등 | 1 |

규칙 하나하나와 실제 kubelet으로 확인한 방법은 [docs/rules.md](docs/rules.md)에 있습니다.

## 동작 방식

```mermaid
flowchart LR
  A[클러스터 API<br>또는 스냅샷 파일] --> B[state<br>조건을 상태로]
  A --> C[capacity<br>노드에 들어가는지]
  B --> D[list / explain]
  C --> D
  A --> E[rules<br>preflight 점검]
  C --> E
  E --> F[판정]
```

- **상태**는 조건의 `type`과 `reason`만으로 판정합니다. kubelet 메시지는 보여주기만 하고
  파싱하지 않습니다. 문구가 버전마다 달라지기 때문입니다.
- **여유량**은 다른 파드를 kubelet이 승인한 값으로 셉니다. kubelet이 리사이즈를 받아들일 때
  쓰는 방식과 같고, 테스트에서 kubelet 메시지의 `used:` 값과 일치했습니다.
- **규칙**은 Pod와 Node 객체만 받는 순수 함수라서, 모든 규칙에 클러스터 없이 도는 테스트가
  있습니다.

자세한 내용은 [docs/architecture.md](docs/architecture.md)를 보세요(영문).

## 다른 도구와의 차이

| 도구 | 하는 일 | 차이 |
|---|---|---|
| [`attune`](https://github.com/kubernetes-sigs/krew-index/blob/master/plugins/attune.yaml) | Attune 오퍼레이터의 정책, 절감액, 리사이즈 이력 | 오퍼레이터 설치가 필요함. `resize-status`는 기본 Pod, Node API만 읽음 |
| [`kubectl-resize`](https://github.com/maxcao13/kubectl-resize) | 리사이즈를 **실행**하는 짧은 문법 | 실행 도구. `resize-status`는 아무것도 바꾸지 않고 결과를 진단함 |
| `vpa-recommendation`, `kubectl-usage` | VPA나 사용량 기반 크기 추천 | 얼마로 요청할지를 알려줌. 리사이즈가 왜 멈췄는지는 다루지 않음 |
| `resource-capacity`, `view-allocations` | 노드·파드별 requests, limits, 사용률 | 현재 할당을 보여줌. 리사이즈 조건은 읽지 않음 |
| `why-pending`, `can-schedule` | 새 파드의 스케줄링 진단 | 스케줄링 단계까지. 실행 중인 파드의 리사이즈는 스케줄러가 아니라 kubelet이 결정함 |

하지 않는 일: 리사이즈 실행, 적정 크기 추천, 특정 오퍼레이터 연동.

## 권한

| 리소스 | 동사 | 용도 |
|---|---|---|
| pods | get, list | 전부 |
| nodes | get | 여유량 계산 (클러스터 전체 `list pods`도 필요). 권한이 없으면 그 부분만 생략하고 알림 |
| pods.metrics.k8s.io | get | 선택. 메모리 limit 축소 시 사용량 비교. 권한이 없으면 경고로 대체 |
| nodes/proxy | get | `--check-kubelet`을 쓸 때만 |

쓰기 권한은 쓰지 않습니다.

## 한계

- kubelet의 CPU manager, Memory manager, swap 설정은 Pod API에 없습니다. `--check-kubelet` 없이는
  추측하지 않고 "확인하지 못했다"고 표시합니다.
- 여유량 계산은 추정입니다. kubelet 판정과 다르면 kubelet 메시지를 보여주고 그쪽을 우선합니다.
- Kubernetes 버전에 따라 동작이 다릅니다.
  [docs/architecture.md](docs/architecture.md#kubernetes-versions)를 보세요.
- 실제 클러스터에서 아직 확인하지 못한 것: Static Memory manager, `LimitedSwap` 노드, Windows 노드,
  파드가 매우 많은 클러스터.

## 문서

문서는 영문입니다.

| | |
|---|---|
| [docs/architecture.md](docs/architecture.md) | 데이터 출처, 상태와 여유량 계산 방식, 패키지 구조, 버전별 차이 |
| [docs/rules.md](docs/rules.md) | preflight 규칙 전체: 무엇을 보는지, 결과, 검증 방법 |
| [docs/development.md](docs/development.md) | 테스트, kind 시나리오, 이미지와 골든 파일 재생성, 릴리스 |

## 라이선스

[Apache-2.0](LICENSE)
