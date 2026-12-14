# PgBase 구현 이력과 현재 상태

2026-12-14 최신 기준: [PR #243](https://github.com/yakisoba0728/PgBase/pull/243)(Windows 호환성·중단 작업 복구, 2026-12-13)에 이어 Dependabot #231–#242 묶음 [PR #244](https://github.com/yakisoba0728/PgBase/pull/244), Windows symlink test 수정 [PR #245](https://github.com/yakisoba0728/PgBase/pull/245), 이미지의 libzstd1·glibc 보안 패치 [PR #246](https://github.com/yakisoba0728/PgBase/pull/246)을 rebase 병합해 main이 `6f0735c7`(schema 75)이 됐다. 2026-11-30부터 주간 Security 실행의 이미지 scan이 libzstd1 CVE-2026-124851(HIGH)로 실패하고 있었고(PR·push 실행은 이미지 scan을 건너뛰어 드러나지 않음), #246 작업 중 glibc CVE-2026-136270(HIGH)이 추가로 나와 둘 다 Debian 수정판으로 고정했다. 같은 commit으로 [v0.6.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.6.0)을 게시했다([release run 49296856576](https://github.com/yakisoba0728/PgBase/actions/runs/49296856576), image `sha256:da245b21bcf414bc94d20c1df6b3d91608344abf6c07b1d25aae24c0aa378148`을 `v0.6.0`·`latest`로 승격, 자산 8개 첨부). 첫 시도에서 PostgreSQL 18.3의 `TestAdministratorTOTPConcurrentLoginsConsumeOneCounter`가 실패해 실패 job만 재실행(attempt 2)해 통과했다. 병합된 원격 branch 44개를 지우고 저장소의 병합 후 branch 자동 삭제를 켰다. 운영은 schema 72 그대로다.

2026-11-23 최신 기준: 운영 `https://pgbase.yaki.kr`을 main `f34fb961`(schema 72)로 업그레이드했다. 서버 코드는 v0.5.0(`66d52205`)과 같고 그 뒤 commit은 문서와 SDK([PR #196](https://github.com/yakisoba0728/PgBase/pull/196))뿐이다. 배포 전 운영은 기록과 달리 2026-11-19에 main `64512f78`(schema 71)로 이미 배포돼 있었고 관리자 4·사용자 2·컬렉션 3·파일 3과 그날의 서버 백업이 있었다. 앱 정지 → DB·파일 백업(`/etc/dokploy/backups/pgbase/20261123T023721Z-schema72-f34fb961`, 서버 안에만 있음) → 격리 PostgreSQL 복원과 새 binary `migrate up`(72/72, 건수 일치) → Dokploy `compose.deploy` deployment `uLGyq2Dr0esFKInD2Vd1T` done → 사후 검증 순서로 진행했고 중단은 약 1분 10초다. 세부는 §21을 따른다. 아래 문단과 §1 표의 이전 값은 당시 기록이다.

2026-11-22 (2차) 최신 기준: main은 `2dbe772a`([PR #193](https://github.com/yakisoba0728/PgBase/pull/193))이고 schema 72다([PR #184](https://github.com/yakisoba0728/PgBase/pull/184)의 `000072`). 직전 릴리스는 v0.4.0(schema 69)이다. 2026-11-22 [v0.5.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.5.0)을 main `66d52205`(schema 72)에서 게시했다([release run 44991601606](https://github.com/yakisoba0728/PgBase/actions/runs/44991601606) gate 통과, Windows self-update는 skip, image `sha256:2ac30ba527671141b63f5e84988025deda72c0b240ec7f07033e4862063eeb37`을 `v0.5.0`·`latest`로 승격, 자산 8개 첨부). 운영은 배포하지 않았고 schema 69 그대로인지 확인하지 않았다. 마지막 운영 배포 기록은 2026-11-18 main `df18bfe3`(schema 69, §17)이고 그 뒤에는 배포하지 않았으며 운영 상태도 확인하지 않았다. main `3ec1a555`의 Full source qualification을 깨뜨린 이미지 build 오류는 [PR #192](https://github.com/yakisoba0728/PgBase/pull/192)가 고쳤다. 세부는 §20을 따른다. 아래 1차 문단과 §1 표의 이전 값은 당시 기록이다.

2026-11-22 최신 기준: main은 `568238916d3854e65f44a2f2572c47eea2e97936`([PR #183](https://github.com/yakisoba0728/PgBase/pull/183))이고 schema 71이다. 최신 릴리스는 v0.4.0(schema 69)이며 그 뒤 20 commit이 tag 없이 main에 있다. 마지막 운영 배포 기록은 2026-11-18 main `df18bfe3`(schema 69, §17)이고 그 뒤 배포 여부는 확인하지 않았다. 2026-11-15 이후의 병합·배포는 §13–§19에 날짜별로 있다. 이 기록 시점에 [PR #184](https://github.com/yakisoba0728/PgBase/pull/184)(schema 72)는 열려 있고 병합되지 않았다. 세부는 §19를 따른다. 아래 문단과 §1 표의 이전 값은 당시 기록이다.

2026-11-15 최신 기준: 관리자 UI 개편을 [PR #142](https://github.com/yakisoba0728/PgBase/pull/142)로 main `588e14a93e828345c2edda760cd4c90381211328`에 병합하고 운영에 배포했다. 같은 날 크기 확대·모션 강화를 [PR #144](https://github.com/yakisoba0728/PgBase/pull/144)로 main `5cb9ea0d`에 병합해 배포했다(§13의 마지막 절). `ui/admin`만 바뀌었고 서버 API와 schema 67은 그대로다. 범위·검증·남은 일은 §13을 따른다. 2026-11-14의 백엔드 재작성과 후속 수정(PR #135–#141, schema 67)은 [재작성 검증](backend-rewrite-validation.md)·[main 독립 검토](final-main-review.md)에 기록돼 있고 이 문서에는 절이 없다. 아래 문단은 그 이전 기록이다.

2026-11-13 최신 기준: PR #124에 이어 [#125](https://github.com/yakisoba0728/PgBase/pull/125)·[#133](https://github.com/yakisoba0728/PgBase/pull/133)을 병합했다. 제품 source `043dc2b3`의 main CI와 전체 signed release gate가 통과했고 [v0.3.1](https://github.com/yakisoba0728/PgBase/releases/tag/v0.3.1)을 게시했다. 같은 source를 운영에 배포해 schema 66/66·health 정상·schema finding 0과 기존 레코드 표시를 확인했다. [구현·검증](production-readiness-2026-11-13.md), [배포](deployment-2026-11-13.md), [남은 결정](next-work.md)을 따른다. 아래 날짜별 문단·§11–§12는 당시 상태의 이력이며 현재 열린 작업 목록이 아니다. 운영 백업은 소유자 요청으로 생성·설정하지 않았다.

2026-11-13 두 번째 병합·배포 후 기준: `backend-fixes`를 [PR #122](https://github.com/yakisoba0728/PgBase/pull/122)로 main `3bec8b3`에 병합하고 `https://pgbase.yaki.kr`에 배포했다(schema 65 그대로). 결과는 [배포 기록](deployment-2026-11-13.md)의 두 번째 절을 따른다. 아래 문단은 병합 전에 쓴 기록이다.

2026-11-13 후속 기준: main은 `64dad0d`(schema 65)이다. 브랜치 `backend-fixes`가 §11의 "UI 재작성 중 발견한 백엔드 문제"를 서버에서 고치고 관리자 UI·SDK를 그에 맞췄다. migration은 추가하지 않았다(schema 65 그대로). 관리자 보안 요청 body의 `currentPassword` 필수화처럼 client가 알아야 할 계약 변경이 있다. 이 기록 작성 시점에 main 병합과 운영 서버 배포는 하지 않았다(대기). 항목별 처리는 §11, 계약 변경과 검증은 §12를 따른다. 아래 문단은 그 전 기록이다.

2026-11-13 병합·배포 후 기준: 새 관리자 UI를 [PR #108](https://github.com/yakisoba0728/PgBase/pull/108)로 main `2912e39`에 병합하고 `https://pgbase.yaki.kr`에 배포했다(schema 65 그대로). 결과는 [배포 기록](deployment-2026-11-13.md)을 따른다. 아래 문단은 병합 전에 쓴 기록이다.

2026-11-13 현재 기준: main은 그대로 `7fbf1db`(schema 65)이다. 관리자 UI를 브랜치 `frontend-rebuild`에서 처음부터 다시 작성했다(React/TypeScript/Vite 유지, 새 디자인 시스템·레이아웃, Go handler에서 도출한 typed API client, 모든 관리자 route, 한국어·영어). 서버 API 계약과 schema 65는 바뀌지 않았다. 이 문서 작성 시점에 main 병합과 운영 서버 배포는 하지 않았으며(대기), 병합·배포는 후속 기록에 남긴다. 검증·미검증 범위와 UI 재작성 중 발견한 백엔드 문제(수정하지 않음)는 §11을 따른다. 아래 2026-11-12 기록은 당시 상태다.

2026-11-12 기준: main은 `7fbf1db`([PR #107](https://github.com/yakisoba0728/PgBase/pull/107))이며 system migration은 `000065`(schema 65) 그대로다. 10-22 이후 [PR #103](https://github.com/yakisoba0728/PgBase/pull/103)(관리자 워크스페이스 정리), [PR #106](https://github.com/yakisoba0728/PgBase/pull/106)(보안 의존성 패치·의존성 통합·Go toolchain 1.26.11·Dokploy 배포 구성), PR #107(PocketBase 스타일 관리자 UI 재구축과 한국어 지원)이 병합됐다. 서버 API 계약은 바뀌지 않았다. `https://pgbase.yaki.kr`(Dokploy Compose)에 `c1e6ef3`을 배포했고 첫 관리자는 아직 없다. 공개 릴리스는 v0.2.3 그대로여서 11월 UI 작업은 릴리스에 없다. 세부는 §2 표의 마지막 행들과 §10, [UI 재구축](admin-ui-rebuild.md), [한국어 UI](admin-korean-ui.md), [배포 기록](deployment-2026-11-12.md)을 따른다. 아래 2026-10-22 기록은 당시 상태다.

2026-10-22 기준: main은 `5c495e1`([PR #92](https://github.com/yakisoba0728/PgBase/pull/92))이며 system migration은 `000065`(schema 65) 그대로다. [PR #87](https://github.com/yakisoba0728/PgBase/pull/87)은 Go toolchain 1.26.10·`golang.org/x/net` v0.60.0·vite 8.3.5·vitest 4.1.12로 예약 Security의 Go·npm 취약점 실패를 해소했고, [PR #88](https://github.com/yakisoba0728/PgBase/pull/88)은 Dependabot 10건을 통합했으며, [PR #89](https://github.com/yakisoba0728/PgBase/pull/89)는 릴리스 restore gate와 OTP 동시성 test를 고쳤다(test만 변경). [PR #90](https://github.com/yakisoba0728/PgBase/pull/90)은 release gate의 race 실행을 17.9 하나로 줄이고 2개 shard로 나눴으며 flake 2건을 고쳤다. 같은 날 저장소를 public으로 전환하고 self-hosted runner 경로(`PGBASE_CI_RUNNER`)를 지웠으며, [PR #92](https://github.com/yakisoba0728/PgBase/pull/92)의 policy test 수정 후 [v0.2.3](https://github.com/yakisoba0728/PgBase/releases/tag/v0.2.3)을 릴리스했다. 로컬 설치는 백업 후 binary를 `ad7783c`로 교체했다(schema 65, doctor 0 finding). 릴리스 결과는 §1 표와 §9를 따른다. 아래 2026-10-01 기록은 당시 상태다.

2026-10-01 기준: main은 `31a9694`([PR #66](https://github.com/yakisoba0728/PgBase/pull/66))이며 system migration은 `000065`(schema 65)까지다. 2026-09-11 이후의 병합은 §2 표의 PR #36–#66 행, CI·운영 항목은 §9에 기록한다. 실제 로컬 설치는 2026-10-01 문서 작성 Mac(Darwin ARM64)에 새로 만든 설치다. 기존 기록의 N1–N5/schema40 설치(`.local/pgbase`, `pgbase-local_data` volume)는 이 Mac에 존재하지 않아 40→65 upgrade가 아니라 fresh install로 진행했다. `scripts/dev-local.sh` 구성(PostgreSQL 17.9 `pgbase-local-postgres-1`/`127.0.0.1:55440`, HTTP `127.0.0.1:8090`, devmail `8025`)에서 `pgbase migrate up`으로 schema 0→65를 적용했고, binary는 main `8568458`(PR #65, `vcs.modified=false`, Go 1.26.8)이다. doctor finding 0, `/health/live`·`/health/ready` 200, 관리자 UI 200, 알 수 없는 경로 404를 확인했다. 새 DB이므로 관리자는 아직 없다(setup token으로 생성). 이전 기록의 데이터 보존이나 공개 배포를 주장하지 않으며 공개 릴리스는 v0.1.0뿐이다.

2026-09-22 현재 기준: PgBase는 PocketBase에서 아이디어를 얻은 독립 PostgreSQL 제품이다. 현재 구현·검증과 후속 우선순위는 [자체 제품 보완 기록](workstreams/independent-product-2026-09-22/README.md)을 따른다. [PocketBase 비교 감사](audits/2026-09-22-pocketbase-comparison/README.md)는 당시 소스 차이를 보존하는 참고 자료이며, 차이 개수를 결함 수·완성률·자동 구현 목록으로 사용하지 않는다. 과거 `232/0/0`도 전체 품질 판정이 아니다.

같은 날 후속 구현: 관리자 계정 관리 API·화면, auth 정책 편집, 가입 프로필 입력, 양 SDK 실시간 상태 알림, 필드 비교 커서 보완을 완료했다. 전체 앱 PostgreSQL/MinIO 통합·race 및 실제 브라우저 8개 흐름을 검증했으며, [후속 검증 기록](workstreams/independent-product-2026-09-22/continuation-validation.md)에 범위와 남은 작업을 명시했다. 아직 로컬 변경이며 설치·공개 배포는 별도다.

2026-09-22 로컬 개발 갱신: 로컬 `origin/main`의 `6993744`를 기준으로 확인한 백업·text ID·관계 접근 설정·builder view·TypeScript JSON 원문 API 공백을 보완했다. 범위, 검증 및 설치·배포와의 구분은 [개발 공백 보완 기록](development-completion-2026-09-22.md)을 따른다. 아래 설치·병합 표는 작성 당시 이력이다.

## Status applicability

This document has a current status section and historical sections. Baseline SHA: `0ea07ff91dabf49d0f0e5f4c55aff53ed7ea291b`; verification SHA: `3bec8b3a35e5ae94bbf7ee0d11b1dc2b9c3c0487`. Historical entries are scoped to their own dated evidence. Run `python3 docs/check-status-index.py` from the repository root to check the applicability index.

기록일: 2026-09-11. 이 문서는 지금까지의 작업을 통합한 현재 상태 문서다. 세부 작업 기록은 [TODO](../TODO.md), 다음 실행 순서와 완료 기준은 [후속 작업](next-work.md), PocketBase와의 차이는 [현재 기능 비교](pocketbase-feature-comparison-current-2026-09-10.md)를 따른다. 과거 감사·마일스톤 문서는 당시 증거를 보존하는 기록이다.

`232/0/0` 비교표는 기능 수용 기록이며 현재 품질 판정은 아니다. 고정 HEAD 독립 감사의 20개 제품 결함과 2개 문서 결함은 [전체 코드 감사](codebase-audit-2026-09-11.md)를 따른다.

감사 원본을 유지한 수정 ledger는 [2026-09-11 결함 수정 및 재검증](audits/2026-09-11/defect-fixes.md)에 있다. 20개 제품 finding의 focused·전체 기능 package·최종 structural-budget policy 검증이 통과했다.

## 1. 현재 기준점

| 항목 | 확인된 상태 |
| --- | --- |
| 현재 저장소 | [yakisoba0728/PgBase](https://github.com/yakisoba0728/PgBase) |
| 최신 main 병합 기준 | 2026-11-22 (2차) 확인: 2026-11-22 [PR #193](https://github.com/yakisoba0728/PgBase/pull/193), `2dbe772a`(그 앞 [PR #192](https://github.com/yakisoba0728/PgBase/pull/192) `6203cf15d2e0b8a9c35e1d21c45078b806d81d1a`), schema 72(`000072_admin_totp_counters.sql`, [PR #184](https://github.com/yakisoba0728/PgBase/pull/184)). `migrations/system`에는 44, 46, 47, 49, 53번이 없다(이유 확인하지 않음). 그 사이 기록은 §13–§20. 이전 기록: 2026-11-22 (1차) [PR #183](https://github.com/yakisoba0728/PgBase/pull/183), `568238916d3854e65f44a2f2572c47eea2e97936`, schema 71(`000071_auth_cleanup_and_token_listing.sql`). 이전 기록: 2026-11-12 [PR #107](https://github.com/yakisoba0728/PgBase/pull/107), `7fbf1db39fdee02d9f52c1a928591ea8797870f6`, schema 65. 이전 기록: 2026-10-22 [PR #92](https://github.com/yakisoba0728/PgBase/pull/92), `5c495e10d900a7acc08b2b757d6348bda666c248`, schema 65. 2026-10-01 기록은 [PR #66](https://github.com/yakisoba0728/PgBase/pull/66), `31a9694aff133eda7404c304d4a970acdb324fe6`. main schema 65(`000065_optional_auth_email_uniqueness.sql`). 2026-09-11 기록의 최신 제품 병합은 [PR #34](https://github.com/yakisoba0728/PgBase/pull/34) `2939f1543e4889c0ffa967eae398c91d0ecbb6ce` |
| N1–N5 개발 기준 | 구현·독립 검토·전체 로컬 인수 및 필수 원격 CI5/5·정상 병합 완료. [기존 설치·인수](workstreams/n1-n5/release-install.md) 완료 |
| N6–N9 소스 기준 | **구현·독립 검토·G5 로컬 인수 및 원격 병합 완료**. 최종 제품/UI `b7674f704e14b07104ebf6f1c9ee5e53092f367e`, 후속 수정은 [PR #35](https://github.com/yakisoba0728/PgBase/pull/35)로 main `53a474143e117251d9b322441508ac85d776ef2a`에 병합. [인수 증거](workstreams/n6-n9/acceptance.md) |
| PocketBase Round 3 검증 소스 | `codex/round3-integration`의 `bd76b1d1aaf28839072fa71e6b05cf39219053e9`. 고정 232행은 구현 232·부분 0·미구현 0. [21행 완료 ledger](pocketbase-unimplemented-completion-round3-2026-09-11.md). 이후 [PR #36](https://github.com/yakisoba0728/PgBase/pull/36)으로 main `5cb721f`에 병합(2026-09-11) |
| 설치 제품 커밋 | 2026-10-22 binary 교체: `ad7783c7296f69253c1dd7583492153daf83268b`([PR #88](https://github.com/yakisoba0728/PgBase/pull/88), Go 1.26.10, `vcs.modified=false`). 이후 PR #89는 test만 바꿨다. 2026-10-01 fresh install: `85684581177d3a7b56b015a01be6163d4a94a1dd`([PR #65](https://github.com/yakisoba0728/PgBase/pull/65)). 이후 PR #66은 test·CI fixture만 바꿔 설치 binary와 동작이 같다. 이전 기록의 설치 제품은 `2939f1543e4889c0ffa967eae398c91d0ecbb6ce` |
| 실제 로컬 설치 | 2026-10-22: 같은 Mac의 설치를 `.local/backups/pre-upgrade-8568458-20261022-173026`에 백업(DB dump·binary·environment·files·SHA256SUMS)한 뒤 binary 교체. schema 65→65, doctor 0 finding, `/health/live`·`/health/ready`·`/admin/` 200, 알 수 없는 경로 404. 관리자는 소유자가 직접 생성할 몫으로 남김. 2026-10-01 문서 작성 Mac에 fresh install. PostgreSQL 17.9, schema 65, `http://127.0.0.1:8090/admin`. 이전 기록의 N1–N5/schema40 설치는 이 Mac에 없었다. doctor 0 finding·readiness·관리자 UI·알 수 없는 경로 404 확인. 관리자 미생성 |
| P8 개발 DB | migration 33–38, 임시 PostgreSQL 18/MinIO 및 populated 복사본 인수 완료 |
| 공개 릴리스 | 최신은 2026-12-14 [v0.6.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.6.0)(main `6f0735c7`, schema 75, [release run 49296856576](https://github.com/yakisoba0728/PgBase/actions/runs/49296856576) attempt 2 gate 통과, image `sha256:da245b21bcf414bc94d20c1df6b3d91608344abf6c07b1d25aae24c0aa378148`을 `v0.6.0`·`latest`로 승격, 자산 8개 첨부). 그 전은 2026-11-17 [v0.4.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.4.0)(main `57507741`, schema 69, §15)과 2026-11-22 [v0.5.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.5.0)을 main `66d52205`(schema 72)에서 게시했다([release run 44991601606](https://github.com/yakisoba0728/PgBase/actions/runs/44991601606) gate 통과, Windows self-update는 skip, image `sha256:2ac30ba527671141b63f5e84988025deda72c0b240ec7f07033e4862063eeb37`을 `v0.5.0`·`latest`로 승격, 자산 8개 첨부). 운영은 배포하지 않았고 schema 69 그대로인지 확인하지 않았다.4.0). 이전 기록: 2026-10-22 [v0.2.3](https://github.com/yakisoba0728/PgBase/releases/tag/v0.2.3), source `5c495e10d900a7acc08b2b757d6348bda666c248`, image `ghcr.io/yakisoba0728/pgbase@sha256:a56d96d4ad748276a963318fcf538eda77a5f635e9fb2459f15273574bb94ccb`(`v0.2.3`·`latest`). 릴리스 run 39768062106 전체 gate 통과(13m14s). `v0.2.0`·`v0.2.1`·`v0.2.2` tag는 gate 실패로 promotion되지 않았다(§9). 이전 릴리스는 v0.1.0 |
| 서버 배포 | 최신: 2026-11-23 main `f34fb961`(schema 72, §21). 이전 기록: 2026-11-19 main `64512f78`(schema 71, Dokploy 기록으로 2026-11-23에 확인), 2026-11-18 main `df18bfe3`(schema 69, §17). 그 뒤(schema 71·72 main 포함)에는 2026-11-22 (2차)까지 배포하지 않았고 운영 상태도 확인하지 않음. 운영에 올리려면 69 → 72 stop–migrate–start가 필요하고 되돌릴 수 없어 먼저 백업이 필요하다(소유자 작업). 이전 기록: 2026-11-12 `https://pgbase.yaki.kr`(Dokploy Compose), source `c1e6ef3bfd341f935fcb236d9559b91535769a8f`. 자동 배포는 꺼져 있고 첫 관리자 setup 대기. 릴리스 이미지가 아닌 source build. [배포 기록](deployment-2026-11-12.md), §10 |
| 비교 대상 | 로컬 PocketBase v0.40.3, `5684ee24f1e88f71a2ede73d20cf547fbd509e16` |
| 승인된 범위 | 로컬에서 구현·검증 가능한 제품 기능. 외부 서버·도메인·실제 provider 계정·공개 패키지 배포는 대기 |

N1–N5 구현·로컬 통합 인수·필수 원격 CI 5개·PR 병합·기존 로컬 설치까지 완료했다. 구현, 개별 검증, 통합 인수, 병합, 설치, 공개 배포를 서로 다른 상태로 기록한다. 저장소 이전과 협업 요청은 있었지만 과거 저장소 상태·현재 collaborator 권한은 이 문서 작성에서 재조회하지 않았으므로 완료 상태를 새로 단정하지 않는다.

## 2. 작업 이력

| 단계 | 완료한 주요 내용 | 근거 / 인수 상태 |
| --- | --- | --- |
| 초기 Production Kernel | 관리자 setup·세션, PostgreSQL schema plan/apply, typed CRUD, cursor·ETag·멱등성, audit/outbox, 내장 UI, doctor·계측·컨테이너 | [초기 handoff](production-kernel-handoff.md), 후속 커밋에서 확장 |
| 데이터 커널·코드 감사 | Record Operations 원자성, 관계 저장·삭제·확장, schema lifecycle, 동시성·실패 처리 및 구조 개선. Membership A0/A/B/C 단계별 rollout artifact, lease/fence, mixed-fleet 호환·doctor·UI recovery 보강 | [8/28](codebase-audit-2026-08-28.md), [8/31](codebase-audit-2026-08-31.md), [9/1](codebase-audit-2026-09-01.md), [9/8](codebase-audit-2026-09-08.md) 감사 기록 및 git 이력. 과거 finding 상태는 후속 수정과 함께 판단 |
| 배포 검증 기반 | 릴리스 검증·서명/attestation 작업 흐름, private release 대응 | PR #25 `3677a6b`. 실제 외부 배포 완료와는 별개 |
| M1 | 공개 가입·로그인·폐기 가능한 Bearer 세션, opt-in 소유자 레코드 API | [PR #26](https://github.com/yakisoba0728/PgBase/pull/26), `52af13d` 병합 |
| M2-A | 관리자 사용자 목록·비활성화·세션 폐기, 암호 변경과 재로그인 정책 | [PR #27](https://github.com/yakisoba0728/PgBase/pull/27), `09d6b7d` 병합 |
| M2–M6 | 인증·권한 확장, SDK, 파일, SSE, View·Batch·작업 및 로컬 개발 환경 | [PR #28](https://github.com/yakisoba0728/PgBase/pull/28), `35af64c` 병합 |
| PocketBase 소스 감사 | 파일별 판독·계약 대조·관리자 UI와 API 공백 조사 | 본문 734개, 생성물/자산 186개, 역사 참고 3개. [판독 목록과 범위](pocketbase-source-audit-2026-09-09/README.md). 현재 재평가는 전체 재판독 아님 |
| P1–P5 | 필드 계약·데이터 보존 rename, 레코드 작업, 인증 설정, 운영 콘솔, API 예제·SDK | [PR #29](https://github.com/yakisoba0728/PgBase/pull/29), `33816df` 병합, 로컬 v21→v23 |
| P6 | 파일 정책/변환, OAuth·HTML 메일, SQL View, multipart Batch, 영구 로그·달력 cron, 웹 백업·Go hooks | [PR #30](https://github.com/yakisoba0728/PgBase/pull/30), `b942391` 병합, 로컬 v23→v28 |
| P7 | hidden/presentable/help, schema import/export, 이메일 OTP, impersonation, Go custom routes | [PR #31](https://github.com/yakisoba0728/PgBase/pull/31), `701256b` 병합, 필수 CI 5개 및 로컬 v28→v32 인수 완료 |
| P8 | 고급 필드, 저장된 S3 설정·파일 이전·백업 저장소, 사용자 Go migration, 추가 hooks | [PR #32](https://github.com/yakisoba0728/PgBase/pull/32), `0d28446` 병합, 필수 CI 5개·로컬 v32→v38 인수 완료 |
| N1–N5 | 자동 migration, public 정적 사이트/SPA, 관리자 CLI, 필드·조회 세부 계약, request/file/mail hooks | 전체 로컬 인수·독립 검토와 [PR #34](https://github.com/yakisoba0728/PgBase/pull/34) 필수 CI5/5·merge `2939f15` 완료. 03:24 KST 기존 PG17/schema38→40 설치·인수 완료 |
| PocketBase Round 2/3 | source audit의 부분·미구현 행을 actual route/service/SDK/UI 효과와 거절·rollback·동시성 근거로 닫음 | Round 2 `211/0/21`, Round 3 최종 `bd76b1d1`에서 `232/0/0`. [current comparison](pocketbase-feature-comparison-current-2026-09-10.md)과 [Round 3 ledger](pocketbase-unimplemented-completion-round3-2026-09-11.md) 참조 |
| Round 3·감사 결함 병합 | Round 3 범위, 2026-09-11 감사의 20개 제품 결함 수정(`275d2e4`), migration `000042`–`000065` | [PR #36](https://github.com/yakisoba0728/PgBase/pull/36), head `7842832` 필수 CI 통과 후 `5cb721f`(2026-09-11) 병합. [결함 수정 ledger](audits/2026-09-11/defect-fixes.md). 설치 안 함 |
| 유지보수·parity remediation | 유지보수 45개 항목(`0228716`), 감사된 PocketBase parity remediation(`d996b9c`), MinIO fixture를 Quay에서 받도록 CI 변경 | [PR #39](https://github.com/yakisoba0728/PgBase/pull/39), head `673ce38` 필수 CI 통과 후 `9a02663`(2026-09-12) 병합. PR 본문 기록: finding 95개 ID, UI 44파일/552 tests, Dart 37 tests. [유지보수 구현 결과](audits/2026-09-11-maintainability-implementation/README.md). 설치 안 함 |
| CI 안정화 | backup 알림 test 동기화와 privacy mock SIGPIPE flake 수정, self-update test 고정 TLS port 제거, main push를 self-hosted runner로 라우팅 | [PR #41](https://github.com/yakisoba0728/PgBase/pull/41) `7ee5fd6`, [PR #42](https://github.com/yakisoba0728/PgBase/pull/42) `6993744`(2026-09-12) 병합. `6993744` main push의 Backend/Frontend/Security 통과 |
| 자체 제품 보완 | 관리자 계정·auth 정책 UI, query/cursor 수정, 파일 단일 byte range, EXIF 방향·GIF/WebP 정지 썸네일, 기존 view import, TS/Dart SDK helper, native Windows self-update, 2-process 실패 인수 | [PR #54](https://github.com/yakisoba0728/PgBase/pull/54), head `35eb230` 필수 CI 통과 후 `8e78392`(2026-10-01) 병합. PR 본문 기록: UI 624 tests, Dart 61 tests, populated schema 40→65 upgrade/recovery. [작업 기록](workstreams/remaining-goal-2026-09-22/README.md), [완료 검증](workstreams/remaining-goal-2026-09-22/completion-verification.md). 설치 안 함. merge commit의 main CI는 §9 |
| 의존성 통합 | Dependabot PR 12개(#43–#46, #48–#53, #55, #57)를 대체: Go module, React/React DOM 19.3.0·vite 8.3.0·jsdom 30.1.0, Docker admin-ui Node 24.21.0·golang digest, sbom-action 0.24.2. #56(@types/node 26)은 Node 24 runtime과 맞지 않아 닫음 | [PR #58](https://github.com/yakisoba0728/PgBase/pull/58), head `c5e9442` 필수 CI 통과 후 `5ccab67`(2026-10-01) 병합. `5ccab67` main push의 Security·Frontend 통과, Backend 실패(§9) |
| CI Node 정렬 | Backend·E2E·Frontend·Security workflow의 `setup-node`를 24.18.0→24.21.0으로 맞춤. `ui/admin` engines `>=24 <25`와 Dockerfile digest는 그대로 | [PR #59](https://github.com/yakisoba0728/PgBase/pull/59) `bf7e5f2`(2026-10-01) 병합. Node 24.21.0 container clean build 2회 결과가 기존 `ui/admin/dist`와 byte 동일해 dist 변경 없음. 같은 실행에서 UI 50파일/624 tests 통과. 첫 PR CI는 runner 충돌(§9)로 실패했고 실패 job 재실행 후 필수 5개 통과 |
| 상태 문서 갱신 | README·TODO·project-status·next-work에 PR #36–#59 병합과 2026-10-01 CI 미해결 항목 기록 | [PR #60](https://github.com/yakisoba0728/PgBase/pull/60) `0efa4ff`(2026-10-01) 병합. 첫 PR CI의 Go unit에서 `TestArtifactShortContentLengthAndBodyDeadlineCleanup`이 실패했고 실패 job 재실행 후 필수 5개 통과(아래 PR #63에서 원인 수정) |
| self-hosted job 격리 | integration job의 PostgreSQL service를 Docker 할당 host port로, MinIO fixture를 job별 compose project·임시 port로 실행(`scripts/test-s3-fixture.sh`). 정리는 자기 project만 제거. Security audit image tag를 run별로 분리 | [PR #61](https://github.com/yakisoba0728/PgBase/pull/61) `4f7fbfa`(2026-10-01) 병합. self-hosted 필수 5개 통과 |
| Windows self-update 권한 검사 | `validSecurityDescriptor`가 소유자가 Administrators인 파일(관리자 권한 실행)에서 실행 사용자 본인의 쓰기 ACE를 거부하던 제품 결함 수정. 다른 사용자·Users·Authenticated Users·Everyone 쓰기와 알 수 없는 소유자는 계속 거부. 회귀 test 추가 | [PR #62](https://github.com/yakisoba0728/PgBase/pull/62) `c1cd442`(2026-10-01) 병합. 브랜치 dispatch와 병합 후 main push의 `windows-2025` Windows self-update 통과 |
| 타이밍 test 안정화 | `TestArtifactShortContentLengthAndBodyDeadlineCleanup`의 정지 응답을 test가 직접 해제하도록 변경, storage settings UI test가 recovery 확인 완료(입력 활성화) 후 조작하도록 변경. test 파일만 변경 | [PR #63](https://github.com/yakisoba0728/PgBase/pull/63) `60cc908`(2026-10-01) 병합. self-hosted 필수 5개 통과, 병합 후 main Backend·Frontend·Security 통과 |
| CI 수정 문서화 | PR #61–#63 결과를 상태 문서에 반영 | [PR #64](https://github.com/yakisoba0728/PgBase/pull/64) `e03c6f1`(2026-10-01) 병합 |
| 알 수 없는 경로 404 | `PublicDir` 미설정 시 nil `*publicsite.Handler`가 `http.Handler` 필드에 typed nil로 들어가 라우터 nil 검사를 통과하고 panic(500)하던 PR #34 이후 결함 수정. 순증가 0줄. 실제 app wiring integration 회귀 test 추가 | [PR #65](https://github.com/yakisoba0728/PgBase/pull/65) `8568458`(2026-10-01) 병합. 수정 전 6개 경로 500 재현, 수정 후 router 404와 동일. 로컬 설치에서 `/foo` 등 404 확인 |
| MinIO fixture source build | 익명 pull이 401인 upstream MinIO image 대신 같은 MinIO/mc release를 고정 upstream commit에서 Go module proxy로 빌드(`tests/filestore/Dockerfile`), hosted runner는 Actions cache 사용. hosted runner에서 5초 기본 timeout을 넘긴 JS filesystem paging test의 timeout을 30초로 조정 | [PR #66](https://github.com/yakisoba0728/PgBase/pull/66) `31a9694`(2026-10-01) 병합. hosted dispatch로 Security·Backup restore drill 통과, hosted Backend PR integration cache miss/hit 통과, self-hosted 필수 5개 통과 |
| Go·npm 보안 패치 | Go toolchain·workflow·golang image 3개·script를 1.26.10, `golang.org/x/net` v0.60.0(govulncheck 13건, 1.26.9의 GO-2026-6809 포함). frontend audit용 vite 8.3.5·vitest 4.1.12, `ui/admin/dist` 재생성 | [PR #87](https://github.com/yakisoba0728/PgBase/pull/87), 필수 CI 통과 후 `4a63de3`(2026-10-22) 병합 |
| 의존성 통합 2 | Dependabot 10건(#68, #74–#79, #81, #84, #85) 통합, `@tiptap/*` 3.31.4 일괄. #80·#82·#83·#86은 사유와 함께 닫음 | [PR #88](https://github.com/yakisoba0728/PgBase/pull/88), `ad7783c`(2026-10-22) 병합 |
| 릴리스 restore gate·OTP flake | 릴리스 모드 restore drill이 후보 이미지 `nonroot`가 쓴 owner-only 파일을 복사하지 못하던 test 결함, 동시 OTP 요청의 rate-limit 경합을 실패로 본 test 결함 수정(test만 변경) | [PR #89](https://github.com/yakisoba0728/PgBase/pull/89), `9535250`(2026-10-22) 병합 |
| release gate 속도·flake | release/manual matrix의 race를 17.9에만, 17.9 race를 `./pgbase`와 나머지 2개 shard로 병렬 실행, race `-timeout 20m`, cli watch·database backup gate flake 수정 | [PR #90](https://github.com/yakisoba0728/PgBase/pull/90), `8267984`(2026-10-22) 병합 |
| shard env policy test | sharded job의 `PGBASE_INTEGRATION_EXCLUDE_PACKAGES`가 integration script policy test로 새던 문제 수정(test만 변경) | [PR #92](https://github.com/yakisoba0728/PgBase/pull/92), `5c495e1`(2026-10-22) 병합 |
| v0.2.3 릴리스 | v0.1.0 이후 첫 릴리스. 전체 gate 통과·promotion·GitHub release | [v0.2.3](https://github.com/yakisoba0728/PgBase/releases/tag/v0.2.3), run 39768062106 |
| 관리자 워크스페이스 정리 | 워크스페이스 간소화와 지원 백엔드 기능 노출(`5927520`). PR #106에 `a6718b2`로도 통합 | [PR #103](https://github.com/yakisoba0728/PgBase/pull/103)(2026-11-12) 병합 |
| 보안 패치·Dokploy 배포 구성 | 보안 의존성 패치와 대기 중이던 의존성 통합, Go toolchain 1.26.11, `deployments/dokploy` 구성과 [Dokploy 문서](dokploy.md), 워크스페이스 구조 예산 조정 | [PR #106](https://github.com/yakisoba0728/PgBase/pull/106), `82411a1`(2026-11-12) 병합. main push Backend·Frontend·Security 통과 |
| 관리자 UI 재구축·한국어 | PocketBase 스타일 워크스페이스 재구축과 rename된 필드 binding 수정(`f7de2f5`), 한국어/영어 전환과 화면 정리(`c1e6ef3`). API 계약·schema 65 유지 | [PR #107](https://github.com/yakisoba0728/PgBase/pull/107), `7fbf1db`(2026-11-12) 병합. main push Backend·Frontend·Security 통과. 기록된 검증: UI 64파일/742 tests, 브라우저 32개 통과·4개 opt-in skip. [UI 재구축](admin-ui-rebuild.md), [한국어 UI](admin-korean-ui.md) |
| 서버 배포 | `https://pgbase.yaki.kr`에 `f7de2f5` 후 `c1e6ef3`을 Dokploy로 배포. 배포 전 DB dump, health 200, 제공 asset SHA256 일치 | [배포 기록](deployment-2026-11-12.md). 릴리스·관리자 생성과는 별개(§10) |
| 관리자 UI 전면 재작성 | 이전 관리자 UI를 지우고 `frontend-rebuild` 브랜치에서 새로 작성. 새 브라우저 suite 15개 시나리오. API 계약·schema 65 유지 | 2026-11-13 브랜치 작업(main `7fbf1db`에서 분기). main 병합·운영 배포 대기. §11 |

M/P 번호는 시기별 작업 묶음이다. 이전 단계에서 제외했던 항목을 후속 단계가 구현한 경우 후속 기록을 우선한다. 예를 들어 과거 M6의 'JS runtime 범위 결정 완료'는 JSVM 구현 완료가 아니다.

## 3. 구현·로컬 적용을 마친 기능 — P7까지

| 영역 | 제공하는 기능 | 상세 계약 |
| --- | --- | --- |
| 데이터·스키마 | 필드 ID 기반 rename, 정확 숫자·JSONB·단일/다중 관계, 복합 인덱스, 제약 preflight, 원자적 plan/apply, 논리 schema export/import | [schema transfer](schema-import-export.md), [P7](phase3-local-contracts.md) |
| 레코드 API | CRUD·ETag·멱등성·서명 커서, 관계 expand/filter/sort, 컬렉션을 가로지르는 JSON/multipart Batch, PUT upsert, 실패 rollback | [공개 API](public-api.md), [P6](phase2-local-contracts.md) |
| 인증·권한 | auth realm, password/OAuth PKCE, TOTP·복구 코드·이메일 OTP, 검증/재설정/이메일 변경, impersonation, 익명/사용자/service 규칙과 관계 경로 인가 | [사용자 관리](user-management.md), [P7](phase3-local-contracts.md), [TODO](../TODO.md) |
| 관리자 데이터 작업 | 필드 옵션·표시/숨김, 필터·정렬, 다중 삭제·부분 실패, JSON export·복제, 열 설정·초안 복구, relation picker 즉석 생성/수정 | [제품 작업 기록](local-product-completion.md), [P7](phase3-local-contracts.md) |
| 인증 설정·메일 | realm별 정책·OAuth 프리셋 30개·프로필 이미지, Apple callback bridge, SMTP 시험, HTML/plain-text 템플릿·미리보기 | [P6](phase2-local-contracts.md). 실제 provider 계정 검증과 구분 |
| 파일 | local/S3 adapter, pending/ready/deleted 수명주기, 필드별 크기·MIME·개수·Required, 보호 토큰, crop/fit/top/bottom 썸네일, Batch 파일 commit·실패 정리 | [P6](phase2-local-contracts.md), [백업](backup-restore.md) |
| Realtime | durable outbox, claim/lease/fence, retry/dead-letter, SSE cursor replay, 매 전달 권한 재확인, 느린 소비자·종료 처리 | [Realtime](realtime.md) |
| 운영 UI | 영구 로그 검색/상세/통계/정리, 달력 cron·timezone/DST·수동 실행, 웹 백업 생성/업로드/다운로드/삭제·새 대상 복원/활성화 | [작업](local-jobs.md), [백업 콘솔](local-backup-console.md) |
| 개발자 도구 | TypeScript SDK와 로컬 pack/설치, auth/CRUD/파일/SSE/관리 API, 컬렉션 API 예제, Go custom route·기본 hooks | [SDK](../sdk/typescript/README.md), [Go routes](custom-routes.md), [확장 범위](extensions-and-client-scope.md) |
| 개발·검증 기반 | 로컬 PostgreSQL/SMTP/MinIO, DB 격리·race·브라우저·SDK 검증, OpenAPI route manifest, 6종 cross-build, 로컬 load/PITR 실험 | [로컬 개발](local-development.md), [검증 기록](local-verification.md) |

여기의 '완료'는 정의한 PgBase 계약의 로컬 인수를 뜻한다. 예를 들어 Required는 기본 scalar에서 SQL NULL 기준이며 파일은 최소 1개 기준이다. PB의 모든 빈 값·필드 수정자·요청 payload와 같다는 뜻이 아니다. 파일의 별도 minSelect는 지원하지 않는다.

## 4. 구현·로컬 인수·설치를 마친 P8

| 작업 | 구현 / 확인한 증거 | 남은 경계 |
| --- | --- | --- |
| editor·geoPoint | schema/API/UI, rich text·HTML source·오프라인 좌표 입력, 좌표 filter/sort, 5 MiB HTML HTTP 왕복 | 로컬 인수 완료. PB 필터/JSON 탐색 및 editor 정규화와 차이 유지 |
| autodate·password | DB 자동 시간, Argon2id, 비노출·초안/복제 제외, retry/replay/rollback, 공개 Go 암호 검증 helper | 로컬 인수 완료. PB bcrypt 설정과 다른 계약 |
| 파일 S3 설정 | 암호화된 revision 설정, secret 보존/clear, API/UI/SDK, Put/Open/Delete 연결 시험 | 로컬 인수 완료 |
| 기존 파일 이전 | durable ledger, copy/hash 검증, cutover, resume/cancel, namespace 재사용 보호, 동일 operation UUID 응답 유실 복구 | 로컬 race·브라우저 인수 완료 |
| 파일 작업 잠금 | 요청 DB 풀과 분리한 coordination 연결, 세대 확인, lease 유실 시 업로드 확정 거절 | 백업·복원 결합 회귀 통과 |
| 백업 S3 | 독립 repository/설정/UI/SDK, 소유 archive 보호·삭제 재시도, pending publication ledger(migration38). 실제 S3 파일 snapshot 복원·원본 객체 삭제 후 로컬 바이트 보존 및 managed 전환 집중 race 통과 | 로컬 전체 회귀 통과 |
| 사용자 Go migration | create/list/up/down, source checksum, tx rollback, schema 잠금/캐시 및 migration 제어 상태 보호 | P8 당시 로컬 인수 완료. 자동 diff/snapshot/history-sync는 후속 N1에서 구현·설치 완료 |
| lifecycle hooks | app/collection/auth/realtime/file-storage settings/import/backup의 before/after·veto·결과 전달 | 로컬 인수 완료. [hook 목록](lifecycle-parity.md)의 partial 항목은 별도 후속 |

상세 계약: [고급 필드](advanced-fields.md), [파일 저장소](storage-settings.md), [백업 S3](backup-s3.md), [사용자 migration](user-migrations.md), [P8](phase4-local-contracts.md).

## 5. N1–N5 통합·원격 병합·설치 완료

| 작업 | 구현한 범위 | 현재 상태와 경계 |
| --- | --- | --- |
| N1 자동 migration | 결정적 canonical snapshot/diff, stable-ID field rename, 의존 순서, 생성 Go source, 지원 가능한 Up/Down, typed irreversible Down, history compare/sync, schema transaction과 함께 기록되는 durable auto-recorder/recovery | migration 40 사용. 외부 Go module·fresh 1→40·v38→v40·doctor·N1→N4 option matrix 통과. collection rename은 기존 domain에 update가 없어 delete/create·irreversible |
| N2 정적 사이트·SPA | `PublicDir`/SPA fallback, CLI·환경·Go options, API/admin/custom route 우선순위, asset 404와 navigation fallback 구분, descriptor-root 경로 격리 | 실제 built asset, deep-link refresh, missing asset/API JSON 404, admin 우선순위 Chromium 통과 |
| N3 관리자 CLI | admin upsert/delete, TOTP 설정·해제, IP allow/deny/list, stable-ID reactivation, session invalidation, last-admin 보호 | migration 39 사용. 실제 PG18 race와 browser TOTP/IP/session/last-admin 통과 |
| N4 필드·조회 | bounded text autogeneration, email/URL denied domains, canonical options, `:lower` filter/rule, geoPoint `.lon`/`.lat`, schema/API/SDK/UI 연결 | explicit input 우선·create-only 생성, collision/replay/rollback, domain preflight, HTTP/Batch/browser 및 N1 snapshot/Up/Down 보존 통과. 미채택 PB modifiers는 문서화된 차이 |
| N5 세부 hooks | record list/view/write, Batch/schema import, 목적별 mail, file token/download/transform의 typed request/result hooks | mutable input 재검증, immutable identity/snapshot, veto·panic·cancel·retry/replay·stream outcome 검증. process-local이며 durable delivery/outbox가 아님 |

N1–N5는 [PR #34](https://github.com/yakisoba0728/PgBase/pull/34)의 필수 CI5/5 통과 후 `2939f15`로 병합됐다. 제출 `432bfaa`와 merge tree는 동일하며 최종 코드 전체 Go unit/race와 PG17+MinIO integration/race·SDK live 근거가 추가됐다. 03:24 KST 같은 제품 SHA의 실제 PG17.9/schema40 설치·인수를 완료했다. 백업/hash와 두 installer 증거 오류로 정상 제품을 rollback한 뒤 복구·최종 성공한 이력은 [설치 기록](workstreams/n1-n5/release-install.md)을 따른다. 공개 release/package/cloud 배포는 이 승인에 포함되지 않는다.

## 6. N6–N9 로컬 통합 — 완료

N6 JSVM과 N7 Dart SDK는 실제 external Go+JS/Dart/Flutter consumer, PG·HTTP·file·SMTP·SSE, same-origin PublicDir와 동일 record/ETag/exact-number 교차 계약을 완료했다. N9는 private/shared composition review, native Darwin update/recovery, 최종6종 CGO0 build와 Windows helper compile을 완료했다. Windows native 실행은 수행하지 않았다.

N8 SQL 콘솔은 parser/role guard, 정확한 결과·cancel, 영구 write identity/30일 heavy-history 정리, API/session-scoped UI와 실제 browser13 시나리오를 완료했다. 마지막 terminal 성공의 durable 저장 전 노출 문제는 `b7674f7`에서 수정했으며 결정적 row-lock red/green과 영향 범위5개 PG race3.439s로 닫았다. Gauss 최종 `0b7fcb65`는 Standards PASS / Spec PASS / open0다.

G5는 전체 Go/PG18+MinIO baseline 실행과 정확한 실패 범위 수정·재검증을 결합한다. 최초 전체 PG 명령의43 package PASS와 두 test fixture 실패, 수정 뒤 성공, 최종 lint0/vet/SDK live+pack/UI build·repro/구조 실측/6build/native metadata를 [최종 인수](workstreams/n6-n9/acceptance.md)에 분리 기록했다. 기존 green N6/N7/N9 전체 인수는 반복하지 않았다.

08:45 KST에 작업 전용 N7/N8/G5 컨테이너6개를 정지했고 data/evidence를 보존했다. 모든 worker/API/UI/browser도 종료했다. live PG17.9 `55440`, HTTP `8090`, MinIO `59000`, 설치 binary와 기존 userdata는 변경하지 않았다. N6–N9는 이후 [PR #35](https://github.com/yakisoba0728/PgBase/pull/35)로 정상 병합됐고, 공개 release/npm/pub.dev/cloud 배포·live 교체는 수행하지 않았다.

## 7. 검증과 실제 수정한 문제

| 시점 / 범위 | 증거 | 해석 |
| --- | --- | --- |
| P1–P5 | UI 450개, 브라우저 8개, Go/PG18 race·SDK·lint/vet·6종 빌드 | 당시 최종 코드 인수 |
| P6 | UI 459개, 브라우저 11개, Go/PG18+MinIO race·SDK·lint/vet | 당시 최종 코드 인수 및 v28 설치 |
| P7 | UI 466개, 전체 브라우저 15개와 후속 P7 5개, Go/PG18+MinIO race, CI 5개 | 병합·v32 설치까지 완료. 테스트 수를 합산하지 않음 |
| P8 병합·설치 | [PR #32](https://github.com/yakisoba0728/PgBase/pull/32) 필수 CI 5개 통과, 로컬 PG17 v32→v38, doctor/readiness·관리자 세션·4종 필드 preview·두 저장소 probe·managed 백업 다운로드/hash | DB·파일·기존 백업·환경·바이너리 사전 보존. S3 실제 왕복은 격리된 MinIO 환경에서 인수 |
| P8 전체 로컬 검사 | Go unit/race·PG18+MinIO integration/race·skip 정책, UI 489/489·typecheck/build, SDK live conformance/pack, lint/vet·6종 빌드·migration/OpenAPI·구조 예산 | 최종 백업 테스트 수정은 패키지 전체 재검사 및 race 100회로 보완 |
| P8 브라우저 | 고급 필드, 실제 파일 local→S3→local, 독립 S3 백업 설정/생성/다운로드/삭제 3개 통과 | 전체 관리자 브라우저 19/19 통과 후 최신 probe 수정에서도 P8 3/3 재검증. 중복 시나리오를 합산하지 않음 |
| P8 DB 업그레이드 | 구버전 실제 CLI/API로 text·integer·JSONB·relation 4레코드 생성 → v32→v38, 해시·행 수 보존, doctor OK | 인수 당시 원본 v32 유지, 복사본/임시 서버 정리. 실제 설치 상태는 상단을 따름 |
| P8 집중 검증 | 고급 필드 rename/View/schema 왕복·권한/Batch, 사용자 migration, 파일 lease 유실, 백업 pending fence | 최종 PG18+MinIO/race 통과. 백업 테스트 종료 동기화는 패키지 전체 재검사로 보완 |
| P8 백업 최종 집중 묶음 | PG18+MinIO race: `internal/backup` 3.761초, `pgbase` 3.493초. 실제 S3 원본 삭제 후 복원 바이트·local/no-secret 설정, 소유 객체 보호·pending fence·managed 전환 | `phase4-backup-s3.log`. 전체 저장소/Go/UI/SDK 인수와는 구분 |
| N1–N5 전체 로컬 인수 | final Go unit/race 24.2초, PG18+MinIO integration/race(`pgbase` 191.613초 등), skip policy 1.163초, UI 492개·typecheck/build/repro, SDK 7/7·live/pack, OpenAPI 115 paths/144 operations, 6종 build, 실제 Chromium 20개와 focused N2/N3/N4 | 독립 Standards/Spec review와 구조 실측 완료. 잘못된 backup product 가설은 exact revert 후 affected unit/race·PG18+MinIO·auto-wait browser로 최종 확인 |
| PocketBase Round 3 최종 검증 | `bd76b1d1`: Go unit/vet, 전체 integration `-p 2`, recordidentity/recordops/query/userauth/realtime/pgbase race, TS build/types/tests 8, Dart analyze+tests 30, SDK text-ID/auth HTTP count 2, UI 44 files/533 tests+build | Chromium auth realm scaffold/duplicate/register/login, base/view/truncate/UI extension 증거는 앞선 schema+UI 통합 head에서 수행. final head는 UI unit/build 재실행. 구조 측정 data 27,498, handwritten 97,941, UI 7,101, production 800줄 초과 0 |

수정과 검증의 대표 사례:

- schema field 재생성으로 파일 metadata를 잃던 경로를 stable ID 갱신으로 변경했다.
- 필수 파일 생성 우회, 같은 Batch의 파일 교체 순서, 불확실한 commit의 선행 object 삭제를 수정했다.
- 구버전 catalog 열 존재 검사와 schema import 관계 DDL 순서를 보강했다.
- 관리자 인증 설정의 요청 전용/응답 전용 필드 매핑 오류와 응답 유실 후 import 복구를 수정했다.
- 5 MiB HTML Batch 응답에 남아 있던 4 MiB 제한을 수정했다.
- S3 이전의 미리보기 ID 오인, 시작 응답 유실의 중복 작업, 상태 조회 실패/복원 후 오래된 ID로 UI가 잠기는 문제를 수정했다.
- 잠금용 DB 풀 고갈, lease 연결 유실 후 구세대 파일 metadata 확정 문제를 보강했다.
- 백업 publication의 영구 pending 기록으로 연결 유실 중 저장소 변경을 차단하는 집중 검증이 통과했다.
- 기존 schema-transfer UI 테스트가 비동기 digest 완료 전에 단언하던 타이밍을 수정했다. 이후 최신 UI 전체 489/489와 typecheck/build가 통과했다.
- 다른 backup publisher가 실행 중일 때 startup recovery가 pending 기록을 정리하던 경쟁을 수정했다. 소유 metadata와 외부 객체를 구분하고 성공한 연결 시험의 삭제 실패/잔여 객체도 검증했다.
- 사용자 migration과 schema Apply의 잠금 대기·stale 계획 거절·공유 캐시 갱신을 직접 검증했다.
- 확대된 8 MiB 레코드/48 MiB 응답 계약에 맞춰 과거 페이지 경계 fixture를 갱신하고 canonical JSON 크기 계산에서 HTML escaping 차이를 바로잡았다.

로컬 재현 로그는 `.local/verification/phase4-*.log`, 업그레이드 결과는 `.local/verification/phase4-populated-upgrade/result.json`에 있다. `.local`은 다른 clone에 포함되지 않을 수 있다. 재현 가능한 테스트 소스는 `internal/{schema,query,recordops,filestore,backup,usermigrate}`, `pgbase`, `ui/admin/e2e/authenticated/phase4.spec.ts`에 보존한다. 자격 증명·실제 환경 파일은 문서에 복사하지 않는다.

## 8. 남은 범위와 문서 사용법

N6–N9 구현·독립 검토·전체 G5 로컬 인수는 `b7674f7`에서 완료했고, 후속 수정까지 main `53a4741`에 병합됐다. PocketBase Round 3 기능 수용은 별도 검증 branch `bd76b1d1`에서 완료했으며 원격 병합·설치·공개 배포와 구분한다. 설치 제품은 여전히 N1–N5/schema40이다. 232/0/0은 고정 비교표의 기능 수용 결과이고 무수정 PocketBase wire/SDK/ORM 호환을 뜻하지 않는다.

클라우드 배포·운영 SLO/RPO/RTO·외부 provider 계정·실제 다중 호스트 partition·공개 패키지 배포는 별도 대기다. 로컬 테스트와 cross-build가 이 증거를 대신하지 않는다. read replica·sharding·다중 프로젝트 control plane·online DDL 같은 장기 확장은 PB 기능 공백 및 현재 로컬 완료 조건과 분리한다.

1. 전체 진행 상황은 이 문서를 읽는다.
2. 다음 구현은 [후속 작업](next-work.md)의 ID·완료 기준을 따른다.
3. 실행 결과는 [TODO](../TODO.md)에 기록하고 이 문서의 상태와 함께 갱신한다.
4. PB 세부 차이는 [현재 기능 비교](pocketbase-feature-comparison-current-2026-09-10.md)와 [Round 3 완료 ledger](pocketbase-unimplemented-completion-round3-2026-09-11.md), 동작 규약은 각 기능 문서를 따른다.
5. 과거 감사의 미구현/미해결 표시는 해당 커밋의 기록으로 읽고 현재 코드와 대조한다.

## 9. 2026-10-01 CI·운영 항목

기록일: 2026-10-01. `gh run list/view`로 확인한 사실만 적는다. 처음 작성 시점에는 모두 열린 항목이었고, 같은 날 PR #61–#63으로 해소한 항목은 상태 열에 표시한다.

| 항목 | 확인된 사실 | 상태 |
| --- | --- | --- |
| 예약 workflow | Security 예약 실행은 2026-09-07부터(마지막 성공 2026-08-31), Backup restore drill은 2026-09-16부터(마지막 성공 2026-09-09) 매회 job이 step 0개, runner 미할당으로 실패했다. 실패 job의 check-run annotation은 "The job was not started because recent account payments have failed or your spending limit needs to be increased"이며, 같은 annotation이 같은 기간 GitHub-hosted PR·push job에도 있다. self-hosted runner job은 과금 대상이 아니어서 실행됐다. 2026-10-01에는 GitHub-hosted job이 다시 시작됐고, 그때 드러난 MinIO image pull `unauthorized`는 PR #66이 source build로 해소했다. 같은 날 branch dispatch에서 Security·Backup restore drill이 GitHub-hosted runner로 통과했다 | 원인 확인: 계정 결제/지출 한도. MinIO 문제는 해소. 결제 설정은 workflow로 고칠 수 없어 저장소 소유자가 Billing & plans에서 확인해야 하며, 그 전까지 예약 실행은 다시 막힐 수 있다 |
| 예약 workflow (2026-10-22) | 10월에는 GitHub-hosted 예약 실행이 다시 돌았다: Backup restore drill 10-07·10-14·10-21 성공, Security 10-05 성공, 10-12·10-19는 `govulncheck` 취약점으로 실패 | Security 실패는 PR #87로 해소. 결제/지출 한도 확인은 계속 소유자 몫 |
| main push CI (2026-10-22) | `4a63de3`·`ad7783c`·`9535250`의 main push Backend/Frontend/Security가 queued. main push는 `PGBASE_CI_RUNNER`(`hyperv`) self-hosted runner로 가는데 `hyperv-pgbase-01`–`03`이 모두 offline이다. 같은 commit은 PR CI와 릴리스 gate가 GitHub-hosted runner에서 검증했다 | 해소. 저장소 public 전환과 함께 `PGBASE_CI_RUNNER`를 지워 모든 job을 GitHub-hosted runner로 보내고 queued run 9개를 취소 |
| 릴리스 gate (2026-10-22) | `v0.2.0` run 39750049397: restore gate가 PostgreSQL 16/17/18 모두 `open objects: permission denied`로 실패(PR #89로 수정) 후 취소. `v0.2.1` run 39756429507: PostgreSQL integration 17.9 통과(24m23s), 16.13·18.3은 `-race`에서 `./pgbase`가 600.1s 기본 timeout, flake 2건으로 실패. 둘 다 promotion 없음 | [PR #90](https://github.com/yakisoba0728/PgBase/pull/90) `8267984`로 수정: race는 17.9에만, 17.9 race를 `./pgbase`와 나머지 2개 shard로 병렬 실행, `-timeout 20m`, flake 2건 수정 |
| Actions 결제/지출 한도 (2026-10-22) | 10:16 UTC PR #90의 GitHub-hosted job이 모두 step 0개로 실패. annotation: "The job was not started because recent account payments have failed or your spending limit needs to be increased". self-hosted runner도 offline이라 CI·릴리스를 실행할 수 없다 | 해소. 같은 날 저장소를 public으로 전환(표준 GitHub-hosted runner 무료, Linux 4 vCPU). 전환 전 git history 비밀값 검사에서 test fixture의 가짜 키 외 발견 없음. GHCR package는 private 유지 |
| main push의 Windows self-update | `8e78392`, `5ccab67`, `bf7e5f2` main push Backend의 GitHub-hosted `windows-2025` job에서 `internal/selfupdate` test(`TestExecutableLockAllowsProbe`, `TestWindowsNativeUpdateLifecycle` 등)가 `update replacement failed`, `invalid update input`으로 세 번 같은 형태로 실패했다. 이 job은 PR에서 실행되지 않으며 필수 check가 아니다. PR #54 본문은 별도 native Windows 환경의 test 통과를 기록한다 | 해소. [PR #62](https://github.com/yakisoba0728/PgBase/pull/62) `c1cd442`: 원인은 관리자 권한 실행 시 Administrators 소유 파일에서 실행 사용자 본인의 쓰기 ACE를 거부한 제품 결함. `c1cd442`·`60cc908` main push에서 Windows self-update 통과 |
| self-hosted 동시 job 충돌 | `5ccab67` main push Backend의 PostgreSQL integration에서 `TestAdministratorS3SettingsHTTPRedactionTestAndRotation`이 503 `storage_unavailable`로 실패했다(08:23:19 UTC). 26초 전 같은 Docker host에서 실행된 PR #59 job이 공용 compose project `pgbase-ci-files`를 정리하며 MinIO container를 제거했다. 그 PR job은 PostgreSQL service container의 port 연결 설정 실패로 시작하지 못했고, 실패 job 재실행은 통과했다 | 해소. [PR #61](https://github.com/yakisoba0728/PgBase/pull/61) `4f7fbfa`: PostgreSQL service는 Docker 할당 port, MinIO fixture는 job별 compose project·임시 port를 사용하고 자기 project만 정리 |
| 의존성 audit | `8e78392` main push Security의 frontend `npm audit --audit-level=high`가 undici high severity advisory로 실패했다. PR #58 병합 후 `5ccab67` main push Security는 통과했다 | 해소 |
| main CI 상태 | `5ccab67`: Backend 실패(Windows self-update와 동시 job 충돌), Frontend·Security 통과. `bf7e5f2`: Frontend·Security 통과, Backend는 Go unit·Observability·PostgreSQL integration 17.9 통과, Windows self-update만 실패. `4f7fbfa`: Windows self-update만 실패(PR #62 이전). `c1cd442`, `60cc908`: 모든 workflow 통과 | 해소. `c1cd442`, `60cc908` main push의 Backend(Windows self-update 포함)·Frontend·Security 모두 통과 |
| 타이밍 의존 test | PR #60 첫 실행의 `TestArtifactShortContentLengthAndBodyDeadlineCleanup`(20ms client timeout)과 PR #59 첫 실행의 `storage-settings-page.test.tsx`(5초 timeout)가 부하 중 실패했다. 각각 client timeout이 test server의 정지 응답을 정상 종료시키는 경합, recovery 확인 완료 전 비활성 버튼을 누르는 경합이었다 | 해소. [PR #63](https://github.com/yakisoba0728/PgBase/pull/63) `60cc908`. 재현되지 않은 시간 의존 test 후보는 PR #63 본문에 목록만 남김 |
| 구조 예산 | `internal/repositorypolicy/loc_budget_test.go`의 handwritten runtime 상한은 106,112줄이며 main은 이 상한에 도달해 있다. PR #62 작업 중 제품 코드에 3줄 주석을 더한 첫 버전이 `TestRuntimeStructuralBudgetsDoNotDrift`에서 실패했다. 제품 코드를 순증가시키는 변경은 다른 곳을 줄이거나 근거와 함께 예산을 조정해야 한다 | 관측 기록 |

설치 상태는 §1 표를 따른다. 2026-10-01 설치는 기존 schema40 설치의 upgrade가 아니라 새 DB의 fresh install이다.

## 10. 2026-11-12 CI·운영 항목

기록일: 2026-11-12. `gh run list/view`, 공개 health 요청, 로컬 실행으로 확인한 사실만 적는다.

| 항목 | 확인된 사실 | 상태 |
| --- | --- | --- |
| main 로컬 확인 | `7fbf1db`에서 `go build ./...`, `go vet ./...`, `go test ./...`(63 package), UI typecheck와 742 tests 통과. 로컬 Go는 1.27.1이어서 고정 toolchain 1.26.11 실행이 아니다. PostgreSQL/MinIO integration·race·브라우저·SDK test는 이 확인에서 실행하지 않았다 | 관측 기록. integration은 11-12 main push CI 결과를 따른다 |
| main push CI | `82411a1`(PR #106)과 `7fbf1db`(PR #107)의 Backend·Frontend·Security 통과 | 통과 |
| 예약 Security | 10-26·11-02·11-09 예약 실행이 실패했다. 11-09 run 42611818483의 원인은 `npm audit --audit-level=high`의 high 1건이다(10-26·11-02 원인은 조회하지 않음). PR #106 이후 11-12 push Security는 통과했다 | 다음 예약 Security 성공으로 확인 필요 |
| 예약 Backup restore drill | 10-28·11-04·11-11 성공 | 통과 |
| 서버 배포 | `https://pgbase.yaki.kr`의 `/health/live`·`/health/ready`가 11-12에 200. 배포 source는 `c1e6ef3`(main `7fbf1db`와 제품 코드 동일, 이후 commit은 문서뿐) | 실행 중 |
| 서버 첫 관리자 | 공개 호스트가 첫 관리자 setup 대기 상태다. 계정은 소유자가 만든다 | 소유자 몫 |
| 서버 백업 | 배포 전 DB dump는 같은 서버의 DB volume에만 있고 파일 volume 백업은 없다. 서버 밖 백업이 없다 | 열림 |
| 로컬 설치 | 11-12 확인 시 `127.0.0.1:8090`이 응답하지 않았다(실행 중이 아님). binary는 10-22 기록의 `ad7783c` 이후 갱신 기록이 없다 | 관측 기록 |
| 릴리스 | 최신 릴리스는 v0.2.3(`5c495e1`). PR #103·#106·#107은 릴리스되지 않았다 | 새 릴리스는 소유자 결정 |

## 11. 2026-11-13 관리자 UI 전면 재작성(`frontend-rebuild`)

기록일: 2026-11-13. 브랜치 `frontend-rebuild`(main `7fbf1db`에서 분기)의 작업이다. 이 기록 작성 시점에 main 병합·릴리스·운영 서버(`https://pgbase.yaki.kr`) 배포는 하지 않았고 대기 중이다. 병합과 배포는 후속 기록에 남긴다.

### 바뀐 것

| 항목 | 내용 |
| --- | --- |
| 범위 | 이전 관리자 UI(`ui/admin/src`)를 지우고 처음부터 다시 작성. 스택(React 19·TypeScript·Vite)은 유지 |
| 디자인·레이아웃 | 새 token 기반 CSS 디자인 시스템(Pretendard). 왼쪽 navigation 하나(Data: collections / Auth: auth collections·users / Operations: logs·jobs·backups·realtime / System: settings·storage·service tokens·schema transfer·schema operations·SQL console·administrators), collection 화면의 Records·Schema·Rules·API 탭, 목록/상세 split view, 실행 중 작업 영역, toast 띠 |
| API client | Go handler에서 도출한 typed API client. 모든 관리자 route를 화면에서 다룬다 |
| 언어·편집 | 한국어·영어. rich text는 Tiptap |
| 조작 | command palette(Cmd/Ctrl+K), keyboard shortcut, route 단위 code splitting |
| 브라우저 test | 이전 suite를 대체하는 새 Playwright suite: onboarding 1개 + authenticated 14개(opt-in backup 1개 포함) = 15개 시나리오. command palette 이동, typed 확인이 필요한 데이터 손실 schema 변경, record editor의 relation 선택 포함 |
| 서버 | 서버 API 계약과 schema 65는 바뀌지 않았다. Go 제품 코드는 수정하지 않았다 |

### 검증한 것과 방법

| 항목 | 결과 |
| --- | --- |
| slice별·전체 실행 | 기능 slice마다, 그리고 통합 후 전체를 격리된 실제 서버(PostgreSQL 17, 실제 CSP 적용)에 대해 실행해 확인 |
| UI unit test | `npx tsc -b` 통과, `npx vitest run` 29파일 153 tests 통과(2026-11-13) |
| 브라우저 suite | 최종 UI(`6ced1a7`)를 embed한 `go1.26.11` source build 두 개(onboarding용·authenticated용, 각자 PostgreSQL 17 DB)에 대해 `npm run test:e2e` 15개 시나리오를 3회 연속 통과(opt-in backup 시나리오 포함). console error·CSP 위반·5xx 응답은 test 실패로 처리 |
| 독립 코드 리뷰 | 세 영역의 독립 리뷰에서 나온 25개 finding을 수정 |

### 검증하지 않은 것

- S3 file storage migration은 일부만 확인했다.
- SQL console을 production binary로 확인하지 않았다(표준 binary에는 SQL console을 켜는 스위치가 없다, 아래 목록).
- Chromium 외 브라우저.
- release gate 실행. CI의 E2E workflow(PostgreSQL 16 Compose)에서 새 suite를 돌리는 것도 이 작업에서는 실행하지 않았다.
- 구조 예산(`internal/repositorypolicy`)과 commit된 `ui/admin/dist` 비교는 마지막 단계에서 다시 맞출 예정이라 이 기록 시점에는 red다.

### UI 재작성 중 발견한 백엔드 문제와 처리

UI를 다시 만들며 서버 응답과 코드에서 관찰한 사항이다. `frontend-rebuild`에서는 서버를 고치지 않았다. 2026-11-13 브랜치 `backend-fixes`(§12)에서 항목별로 고치거나 의도된 동작으로 문서화했고, migration이 필요한 부분은 열어 두었다. 각 항목 뒤의 굵은 글씨가 처리 결과다.

1. IP allowlist 저장이 호출자 자신의 주소를 검사하지 않아 스스로를 차단할 수 있고, 호출자 주소를 돌려주는 endpoint가 없다. **수정.** `GET`/`PATCH /api/admin/profile/ip-allowlist`가 `clientAddress`(login·session 검사와 같은 trusted-proxy 해석)를 돌려주고, 그 주소를 포함하지 않는 비어 있지 않은 목록은 409 `ip_allowlist_excludes_caller`로 거부한다. 목록 변경(비우기 포함)에는 `currentPassword`가 필요하다. UI는 서버가 본 주소를 보여 주고 저장 전에 같은 검사를 한다. 우회 경로는 CLI `pgbase admin ip`다.
2. 관리자가 자기 비밀번호를 바꿀 때 현재 비밀번호를 요구하지 않는다. **수정.** `PATCH /api/admin/profile`은 `{currentPassword,email?,newPassword?}`를 받는다. 틀리면 403 `current_password_invalid`이고 login limiter에 실패로 집계된다(반복 시 429). 비밀번호 변경은 그 계정의 모든 session을 끝낸다. email 변경은 이전 주소로 보낸 password-reset link와 OTP를 무효화한다. 다른 관리자 계정 route의 자기 자신 password-reset은 409로 막았다. 같은 step-up 검사를 관리자 생성·활성/비활성·다른 관리자 비밀번호 재설정에도 적용했다(session 강제 종료는 비밀번호 없이 가능).
3. auth collection을 삭제하거나 이름을 바꿔도 auth 등록이 남거나 그대로 유지된다. **수정.** plan/apply로 auth collection을 지우면 짝인 realm을 같은 transaction에서 지운다(사용자가 있으면 `auth_collection_has_users`, 기본 realm은 `default_auth_collection_protected`로 거부). 이름을 바꾸면 realm과 그 이름을 가리키는 realm relation field도 바뀐다. 다른 realm이 쓰는 이름으로의 변경은 `auth_collection_name_taken`으로 plan 단계부터 거부한다. 다른 realm의 relation이 가리키는 collection의 삭제는 `collection_referenced`로 거부한다. schema가 관리하는 realm을 `DELETE /api/admin/auth-collections/{id}`로 지우면 409 `conflict`(details `managed_by_schema`)다.
4. `collections/plan`으로 만든 auth collection에는 system field와 realm이 없다. **수정(거부).** plan/apply는 `type: auth` 생성을 422 `auth_requires_schema_import`로 거부한다. auth collection은 `GET /api/admin/collections/scaffolds`의 scaffold를 schema import로 적용해 catalog collection과 realm을 함께 만든다. UI의 auth collection 생성도 이 경로를 쓴다.
5. schema designer에서 바꾼 field가 auth 등록에 반영되지 않는다. **수정.** designer가 추가·변경·이름 변경·삭제한 field만(field id 기준) 같은 transaction에서 realm에 반영한다. 이름 변경은 사용자 값을 옮기고 삭제는 값을 지운다. realm 검증을 그대로 거치며(`invalid_auth_fields`, `auth_profiles_incompatible`), realm에만 있는 field 이름과 겹치면 `realm_field_exists`로 거부한다. realm PATCH는 생략한 fields·rules를 row lock 아래에서 보존한다.
6. view sample이 uuid를 byte 배열로 돌려준다. **수정.** uuid column은 표준 문자열로 돌려준다.
7. schema를 한정하지 않은 view SQL이 세부 내용 없이 409를 돌려준다. **수정.** 거부된 view SQL은 422 `invalid_view_sql`이며 `details["view.sql"]`에 실패한 검사를, 분석 실패에는 PostgreSQL message·SQLSTATE·위치를 담는다(행 실행 실패는 SQLSTATE만).
8. `invalid_rule` 오류가 어느 rule인지 알려주지 않는다. **수정.** `details["rules.<action>"]`에 `invalid_syntax`/`invalid_rule`, syntax 오류에는 `rules.<action>.position`(1부터 센 문자 위치, `@request` 치환을 거슬러 계산)을 담는다.
9. rule에서 `id`·`created_at`·`updated_at`을 참조할 수 없다. **수정.** root, relation hop 뒤, `@collection` 아래에서 세 system field를 해석한다.
10. relation field가 `docs/user-access.md`의 설명과 달리 공개 접근을 막지 않는다. **의도된 동작(문서화).** 서버는 모든 relation 경로를 대상 collection의 view rule로 검사한다. 문서의 옛 설명을 고쳤고, 익명·사용자 호출자에 대한 relation 경로 권한을 integration test로 고정했다.
11. `pgbase serve`는 backup job을 등록하지 않는다. **수정.** backups directory가 있으면 `pgbase.managed-backup`을 등록한다. upgrade 동작은 §12의 백업 retention 항목을 따른다.
12. request log에 clientIP와 auth 값이 없다. **일부 수정.** durable entry의 client IP가 `/32` netmask 없이 기록되고, 해석할 수 없는 peer 주소가 batch 전체 insert를 실패시키지 않으며, IPv6 zone은 버린다. 두 값은 `logs.includeIP`/`logs.includeAuth` 설정이 켜졌을 때만 기록됨을 문서화했다. **열림:** service-token 요청의 principal 기록은 `auth_kind` column이 `admin`·`user`만 받아 migration이 필요하다.
13. log level·검색·기간별 통계·조건부 삭제 API가 없고 dead-letter event 목록도 없다. **수정.** `GET /api/admin/logs?q=`(route·client IP·auth kind/id 부분 문자열), `GET /api/admin/logs/statistics?from&to`, `DELETE /api/admin/logs?to=`, `GET /api/admin/realtime/dead`. request log에는 별도 level이 없고 `statusClass`가 심각도 filter임을 문서화했다. **열림:** log 검색과 dead-letter 목록은 전용 index 없이 table을 훑는다. index에는 migration이 필요하다.
14. users 목록에 `authCollectionId`, 검색, 개수, 단건 조회가 없다. **수정.** 행에 `authCollectionId`, `authCollectionId`·`q`(정확한 id 또는 email, index 사용) filter, `total=true`(10,000에서 멈추고 `totalCapped`), `GET /api/admin/users/{id}`. **열림:** 부분 문자열 검색은 맞는 index가 없어 제공하지 않는다(migration 필요).
15. token policy의 `keyConfigured`가 항상 false다. **의도된 동작(문서화).** 저장된 policy에는 항상 key가 있어 목록의 행은 `true`이고, 저장된 policy가 없는 purpose는 목록에 나오지 않는다.
16. 여러 endpoint의 서버 오류에 field 단위 세부 정보가 없다. **일부 수정.** auth policy·provider·token policy·auth record 생성·realm 삭제, settings(거부된 경로), rule, view SQL 오류가 `error.details`에 field를 담는다. **열림:** storage·backup·import endpoint, SMTP 주소 검사(mail client 내부에서 일어남)는 아직 field 정보가 없다.
17. settings PATCH가 숫자 null을 0으로 다룬다. **수정.** null은 400 `invalid_settings`(거부된 경로를 details에)로 거부한다. 예외로 list key 세 개(`proxy.trustedProxyCIDRs`, `rateLimits.rules`, `rateLimits.excludedIPs`)는 null을 빈 목록으로 받고, GET은 빈 목록을 `[]`로 돌려준다.
18. auth policy·provider·template에 revision이 없다. **수정.** policy·provider·template·SMTP 응답에 `etag`가 있고, PUT은 `If-Match`(또는 아직 없는 값에는 `If-None-Match: *`)를 받아 바뀐 경우 412 `precondition_failed`로 거부한다. header가 없으면 이전처럼 무조건 쓴다.
19. backup이 끝나는 순간 `GET /backups`가 500을 돌려줄 수 있다. **수정.** local 목록이 읽는 도중 retention으로 지워진 receipt를 건너뛴다(S3 목록과 같은 동작).
20. 실행 중인 backup을 나열하는 endpoint가 없다. **수정.** `GET /api/admin/backup-jobs`가 이 process에서 실행 중인 create/restore(최대 하나)를 돌려준다.
21. 목록 응답에 total과 file metadata가 없다. **일부 수정.** native record 목록에 opt-in `total=true`(`totalItems`, 10,000에서 멈추고 `totalCapped`)를 더했다. 기본 응답은 그대로다. **열림:** file metadata 일괄 조회는 없다(thumbnail은 여전히 행·field마다 요청 하나).
22. 표준 binary에는 SQL console을 켜는 스위치가 없다. **수정.** `PGBASE_SQL_CONSOLE_COMPILER_URL`·`PGBASE_SQL_CONSOLE_READ_URL`·`PGBASE_SQL_CONSOLE_WRITER_URL` 세 개를 모두 설정하면 읽기 전용으로 켜진다. 기본은 꺼짐이고 일부만 설정하면 시작 오류다.

`backend-fixes` 작업 중 확인했지만 고치지 않은 것(열림):

- `pg_catalog`의 view를 거치는 view SQL은 view 의존성 검사를 우회한다.
- migration snapshot replay는 이번에 더한 realm 일관성 검사(위 3–5)를 거치지 않는다.
- SMTP 설정 오류의 field 단위 세부 정보(위 16).

## 12. 2026-11-13 백엔드 수정(`backend-fixes`)

기록일: 2026-11-13. 브랜치 `backend-fixes`(main `64dad0d`에서 분기)의 작업이다. §11 목록의 처리 결과는 위에 항목별로 적었다. migration은 추가하지 않았고(`git diff --stat main..HEAD -- migrations`가 비어 있음) schema는 65 그대로다. 이 기록 작성 시점에 main 병합·릴리스·운영 서버 배포는 하지 않았고 대기 중이다.

### client가 알아야 할 계약 변경

| 영역 | 변경 |
| --- | --- |
| 관리자 profile | `PATCH /api/admin/profile` body가 `{currentPassword,email?,newPassword?}`다. 이전의 email만 보내는 body는 거부된다. `PATCH /api/admin/profile/ip-allowlist`는 `{currentPassword,prefixes}`이고 두 allowlist 응답에 `clientAddress`가 있다 |
| 관리자 계정 | `POST /api/admin/administrators` `{currentPassword,email,password}`, `PATCH /api/admin/administrators/{id}` `{currentPassword,active}`, `POST .../{id}/password-reset` `{currentPassword,newPassword}`. 자기 ID의 password-reset은 409 `administrator_conflict`. TypeScript·Dart SDK의 해당 method에 `currentPassword` 인자가 더해졌다(호출 코드 수정 필요) |
| 새 오류 code | 403 `current_password_invalid`, 409 `ip_allowlist_excludes_caller`, 422 `auth_requires_schema_import`·`invalid_view_sql`, 412 `precondition_failed`, details code `auth_collection_has_users`·`default_auth_collection_protected`·`auth_collection_name_taken`·`collection_referenced`·`managed_by_schema`·`has_users`·`realm_field_exists`·`invalid_auth_fields`·`auth_profiles_incompatible`, rule의 `invalid_syntax` |
| 조건부 쓰기 | auth policy·OAuth provider·mail template·SMTP의 읽기 응답에 `etag`. PUT이 `If-Match`/`If-None-Match: *`를 받고 어긋나면 412. header가 없으면 이전과 같다 |
| settings | null 값은 400 `invalid_settings`(details에 경로). list key 세 개는 null을 빈 목록으로 받고, GET은 빈 목록을 `[]`로 돌려준다(이전에는 null일 수 있었다) |
| request log | `DELETE /api/admin/logs`는 query가 없으면 전부 삭제(204, id 재시작), `?to=`만 있으면 그보다 오래된 entry를 지우고 `{deleted}`. 그 밖의 query나 잘못된 `to`는 400 `invalid_request`(전체 삭제로 해석하지 않음). 목록에 `q`, 통계에 `from`/`to` |
| total | native record 목록 `total=true` → `totalItems`·`totalCapped`, 관리자 users 목록 `total=true` → `total`·`totalCapped`. 둘 다 10,000에서 멈춘다. 요청하지 않으면 응답은 그대로다 |
| 새 endpoint | `GET /api/admin/users/{id}`, `GET /api/admin/backup-jobs`, `GET /api/admin/realtime/dead`, users 목록의 `authCollectionId`·`q`, auth collection records의 `after`/`nextAfter` |
| SQL console | 새 환경 변수 `PGBASE_SQL_CONSOLE_COMPILER_URL`·`PGBASE_SQL_CONSOLE_READ_URL`·`PGBASE_SQL_CONSOLE_WRITER_URL`. 기본은 꺼짐([배포 문서](deployment.md)) |
| auth collection | plan/apply의 `type: auth` 생성 거부, 삭제·이름 변경이 realm과 함께 처리됨, designer field 변경이 realm에 반영됨, realm PATCH가 생략한 fields·rules를 보존 |
| 백업 retention | 하나의 값만 적용된다: Settings의 `backups.keep`이 0보다 크면 그 값, 아니면 Backup storage의 보관 개수(`PGBASE_BACKUPS_RETENTION`은 storage 설정 행을 처음 만들 때만 씀). `backups.keep = 0`은 "설정 안 함"이다 |
| upgrade 동작 | `pgbase serve`가 처음으로 `pgbase.managed-backup`을 등록할 때, 이전 binary에서 효과가 없던 저장값 `backups.enabled`/`backups.keep`을 지우고 경고를 남기며 job 행은 꺼진 상태로 만든다. 따라서 upgrade만으로 retention이 바뀌거나 예약 백업이 시작되지 않는다. managed-backup job 행이 이미 있던 설치(자체 backup manager를 쓰는 embedding)는 저장값을 유지하며, 거기서는 `backups.keep = 0`이 이제 "모두 보관"이 아니라 Backup storage retention을 따른다. 저장값을 지울 수 없으면 job을 등록하지 않고 오류를 남긴다 |

### 검증한 것과 방법

로컬 Go는 1.27.1이므로 모든 Go 명령은 `GOTOOLCHAIN=go1.26.11`로 CI와 같은 toolchain을 썼다.

| 항목 | 결과 |
| --- | --- |
| Go 정적 검사 | `gofmt -l .` 빈 출력, `go build ./...`, `go vet ./...`, `go vet`(`integration`, `integration multiprocess`, `integration releaseartifacts`, `cosignintegration` tag 각각, `GOOS=windows`의 `./internal/cli/...`·`./internal/selfupdate/...`), `scripts/lint-go.sh` 통과 |
| Go unit | `scripts/test-go-unit.sh -count=1` 통과(구조 예산 test 포함) |
| PostgreSQL integration | PostgreSQL 17 container와 저장소의 MinIO fixture(`scripts/test-s3-fixture.sh`, 별도 project 이름)로 `scripts/test-go-integration.sh -count=1` 통과(skip allowlist 검사 포함). host에 `pg_dump`/`pg_restore`가 없어 container 안에서 실행하는 wrapper를 PATH에 두었다 |
| SDK | TypeScript SDK `npm ci`·`npm test` 통과, `examples/user-notes` test 통과. `TestSDKPublicRecordHTTPConformance`와 main push에서만 도는 `TestAdministrationSDKsAgainstRealHTTPServer`는 TypeScript 부분을 통과하고 Dart 부분에서 `dart` 실행 파일이 없어 실패했다(환경). 관리자 SDK acceptance consumer(`tests/sdk-acceptance/admin_http.mjs`, `sdk/dart/tool/admin_http_acceptance.dart`)는 step-up 인자가 빠져 있어 고쳤다(PR CI에서는 돌지 않아 드러나지 않던 부분) |
| Observability | dashboard JSON, promtool rule 검사, dashboard PromQL 검사, `go test ./tests/observability` 통과 |
| Security | `govulncheck ./...` 호출되는 취약점 0, `ui/admin`의 `npm audit --audit-level=high` 0건 |
| route 계약 | `TestOpenAPIRouteContract` 통과(`docs/openapi.routes.json`이 route table과 일치) |
| 관리자 UI | `npm run typecheck`, `npm test`(33파일 181 tests), `npm run build` 통과 |
| 내장 UI | `rm -rf dist && npm ci --ignore-scripts && npm run build` 결과를 commit했고 그 뒤 `npm run verify:dist` 통과. `deployments/Dockerfile`의 `admin-ui` stage로 만든 dist가 commit된 dist와 byte 단위로 같다 |
| 브라우저 suite | 이 브랜치 binary(`go1.26.11` build)와 PostgreSQL 17 DB 두 개(onboarding·authenticated)로 `npm run test:e2e` 18개 시나리오를 2회 연속 통과(opt-in backup 포함). allowlist 시나리오는 서버가 본 주소를 응답에서 읽으므로 Compose(E2E workflow)의 Docker gateway 주소에서도 같은 검사다. 기존 15개는 수정 없이 통과했고, 관리자 생성의 현재 비밀번호 요구, profile 비밀번호 변경의 현재 비밀번호 요구, 호출자 주소를 뺀 IP allowlist 거부(UI와 서버 409) 3개를 더했다. 비밀번호 변경·allowlist 시나리오는 test 안에서 만든 일회용 관리자로 실행한다 |
| 구조 예산 | handwritten runtime 120,725 → 122,119(Go 94,993 → 96,262, UI 25,732 → 25,857), exported declaration 1,595 → 1,602, UI export 780 → 791, data group 28,545 → 28,912, `internal/query` 7,904 → 7,952. 근거는 `internal/repositorypolicy/loc_budget_test.go`의 2026-11-13 주석 |
| docs 검사 | `python3 docs/check-status-index.py`, `python3 docs/check-review-links.py` 통과 |

### 검증하지 않은 것

- Dart SDK는 이 환경에 Dart가 없어 compile·test하지 않았다. TypeScript SDK와 대조해 읽기만 했다. PR의 필수 check "PostgreSQL integration / 17.9"의 SDK conformance가 Dart 변경의 첫 compile이 된다.
- 운영 서버(`https://pgbase.yaki.kr`)에서의 upgrade 동작. 배포는 대기 중이다.
- Chromium 외 브라우저, release gate, CI의 E2E workflow(PostgreSQL 16 Compose).
- main push·수동 실행에서만 도는 단계: unit·integration의 `-race` 실행, multi-process durability, Windows self-update, macOS terminal, release phase artifacts, private attestation(cosign) 검증, 관리자 SDK acceptance의 Dart 부분.

## 13. 2026-11-15 관리자 UI 개편(`feat/admin-ui-overhaul`)

기록일: 2026-11-15 KST. main `47e8d852`(schema 67)에서 분기한 `feat/admin-ui-overhaul`을 [PR #142](https://github.com/yakisoba0728/PgBase/pull/142)로 squash 병합했다(main `588e14a9`). 바뀐 곳은 `ui/admin`(소스·test·E2E·dist)뿐이다. migration, 서버 API, SDK는 바뀌지 않았다.

### 바뀐 것

- **디자인 토큰**: 고정 간격 스케일(`--sp-*`), 굵기 3단계, z-index 층, 모션 시간·곡선, 그림자 2단계를 추가했다. `tokens.css` 밖에 px 글꼴 크기와 색 리터럴이 없다.
- **공용 컴포넌트**: `QueryView`와 `combineQueries`가 로딩·오류·새로고침 실패 상태를 맡는다. `Table`/`Row`가 목록 셸과 행 열기 동작을 맡는다. `Input`/`Select`/`Textarea`가 유일한 폼 컨트롤이고 `Field`가 그 위에 있다. 알림은 `Notice` 하나, 모달 셸은 `.modal` 하나다. `Unavailable`, `GroupCheckbox`, `WindowNotice`, `FileButton`을 추가했다. 화면별 클래스 변형(`.ops-control`, `.schema-input`, `-pair`·`-actions`·`-section` 계열)은 공용 클래스로 합쳤다.
- **화면 간 동작**: 페이지 폼의 저장은 상단 `SaveBar`, pane 편집기의 저장은 pane 바닥이다. 파괴적 동작은 pane 바닥 왼쪽 또는 폼 맨 아래 위험 구역에 둔다. 확인은 세 단계다: 되돌릴 수 있으면 실행취소 토스트, 단건 삭제는 일반 확인, 대량·복구 불가는 이름 입력.
- **대규모 사용**: 레코드 일괄 삭제는 batch endpoint를 쓰고 진행률·취소·실패 재시도를 보여 준다. 필터 결과 전체 선택은 최대 20,000건이다. dead event 일괄 재시도, 목록 10페이지 창, 설정 구역 내비, 서비스 토큰 scope 표의 전체 선택·검색, 팔레트 사용자 검색, 500행 초과 SQL 결과 가상화, 백업·복원 업로드 진행률을 추가했다.
- **꺼진 기능**: 백업 route는 `PGBASE_BACKUPS_DIRECTORY`가 있을 때만 등록된다. 목록 요청의 404를 "꺼져 있음"으로 해석해 안내하고 만들기·업로드를 비활성화한다. SQL console과 저장소 탭도 같은 `Unavailable` 표시를 쓴다.
- **시각·모션**: guest 화면(login·reset·setup)이 같은 카드를 쓴다. 화면 전환, 상세 pane 열림·닫힘, 대화상자·팔레트·드롭다운·토스트, 탭 밑줄 이동, 새 행 강조, 통계 값 교체에 전환을 넣었다. `prefers-reduced-motion`이면 전역 규칙 하나로 모두 꺼진다. nav의 "최근" 구역과 하단 토스트 띠를 없앴다.

### 사용자가 알아야 할 동작 변화

- 레코드 일괄 삭제는 컬렉션 이름을 입력해야 한다.
- 스키마 필드·인덱스 제거는 확인 없이 실행되고 토스트에서 되돌린다.
- 백업 복원은 동의 체크박스 대신 archive 파일명을 입력한다. 로그 전체 삭제는 "Logs"를 입력한다.
- polling이나 재조회가 실패하면 이전 데이터를 유지하고 "새로 고치지 못함 / 다시 시도" 알림을 보인다.
- API 탭 pane을 닫아도 URL에 `endpoint=`가 남지 않는다.

### 수정한 결함

전수 조사에서 약 35건, 개편 후 신규 코드 리뷰에서 8건, browser suite에서 1건을 고쳤다. 주요 항목:

- 대화상자 안에서 텍스트를 드래그하다 밖에서 놓으면 닫히던 문제(일회성 token 표시 포함).
- polling 한 번 실패로 이미 받은 데이터가 오류 화면으로 바뀌던 문제(jobs, realtime, logs, SQL 결과 등).
- 파일 교체 뒤 다른 필드를 저장하면 나던 거짓 412.
- 정책 저장 뒤 dirty가 풀리지 않아 이동이 막히던 문제.
- 2페이지 이후 관리자를 여는 deep link가 빈 화면이던 문제.
- 로딩 skeleton의 메뉴 버튼으로 drawer를 열면 닫을 때 포커스가 돌아오지 않던 문제. 개편 전 build에서도 재현됐다.

### 검증한 것과 방법

- Node 26.13.0 로컬: `npm run typecheck`, `npm test`(71파일/381 tests), 깨끗한 `npm run build`.
- `go test ./ui/admin/ ./internal/repositorypolicy/` 통과.
- 로컬 PostgreSQL 17과 실제 binary에 대해 browser suite: authenticated 23 통과·1 opt-in skip, onboarding 1 통과. 추가한 시나리오는 필터 일괄 삭제(필터 밖 레코드 보존), 체크한 행만 삭제, 파일 업로드·교체, 확인 단계, 팔레트 사용자 검색, API 탭 URL이다.
- PR 필수 CI 5개 통과. Frontend check가 Node 24로 다시 build한 dist와 commit된 dist의 일치를 확인한다.
- 운영 배포: Dokploy 배포 `done`. 운영 `/admin/`의 진입 JS·CSS가 병합된 dist와 파일명·SHA-256까지 일치한다. `/admin/login`·`/admin/collections` 200, 인증 없는 `/api/admin/session` 401.

### 검증하지 않은 것

- 운영에 로그인한 화면 확인, 서버 `doctor`, binary 일치 job. 배포 전 서버 dump도 뜨지 않았다.
- 초기 setup 화면과 login OTP 단계의 browser 확인.
- 다크 테마와 900px 미만은 일부 화면만 봤다.
- 마지막 browser suite 실행 뒤의 CSS 한 규칙 변경(nav 하단 영역).
- Chromium 외 브라우저, CI의 E2E workflow, release gate.
- 로컬 개발 서버의 요청 log에 0–3ms짜리 500 응답이 찍혔다. 원인은 확인하지 않았다(UI 변경과 무관한 관찰).

### 계획과 달라진 것

- `Toolbar` 컴포넌트는 만들지 않고 공용 클래스를 유지했다. `Table`은 열 정의·정렬이 없는 얇은 셸이다.
- 작업 실행 이력은 서버 endpoint가 없어 건너뛰었다.
- 서비스 토큰의 64는 발급 한도가 아니라 목록 조회 limit이어서 생성 버튼을 막지 않았다.
- `QueryView`로 옮기지 않은 화면: 레코드 편집기, API 탭, 컬렉션 nav, 관계 선택기, plan 검토, 로그 통계 띠.

### 후속: 크기 확대와 모션 강화([PR #144](https://github.com/yakisoba0728/PgBase/pull/144))

기록일: 2026-11-15 KST. 소유자가 배포된 화면을 보고 글자와 표시 요소가 전반적으로 작다고 했고, 애니메이션을 더 많이·부드럽게 넣어 달라고 했다. `feat/admin-ui-scale-motion`을 squash 병합했다(main `5cb9ea0d`). `ui/admin`만 바뀌었다.

- **크기 기준**: PocketBase v0.40.6의 stylesheet(`ui/src/css/vars.css` 등)에서 값을 확인했다. 본문 14/22px, 작은 글자 13px, 버튼 45/35px, 표 셀 45px, nav 항목 45px. 크기만 참고했고 배치·색·글꼴은 PgBase 것을 유지한다.
- **토큰 변경**: 본문 13/20→14/22px, 작은 글자 12→13px, 가장 작은 글자 11→12px, 제목 16→18px, 컨트롤 36/30→40/34px, 표 행 40→48px(헤더 36→40px), nav 항목 30→38px, 페이지 헤더 56→64px, 탭 30→40px, 아이콘 16/14→18/16px, chip 22→26px, 체크박스 16→18px. 정보를 담은 가장 작은 글자 사용처 약 20곳은 13px로 올렸다.
- **JS 상수**: `RecordsTable`·`SqlResult`의 행·헤더·체크 열 크기를 토큰에서 읽는다. 고정 id 열의 offset도 체크 열 폭을 따른다.
- **모션**: 시간 120/180/320ms, 감속 곡선과 spring 곡선(`linear()`, cubic-bezier 대체). 화면 간 View Transition(본문·제목만), 탭 방향 전환, 테마·guest→app 교차 페이드, 행 순차 등장, 스키마 필드 재배치(FLIP), nav 현재 항목 이동, 메뉴의 기준점 확대, 대화상자 spring, 토스트 남은 시간, 체크 표시 그리기. reduced-motion 규칙이 지연·View Transition·FLIP까지 끈다.
- **검증**: `npm run typecheck`, `npm test`(72파일/386 tests), 깨끗한 build, `go test ./ui/admin/ ./internal/repositorypolicy/`, 로컬 backend 대상 browser suite 23 통과·1 opt-in skip. 첫 browser 실행에서 고정 id 열이 옆 셀 클릭을 가리는 회귀 1건을 찾아 고쳤다. 20개 route를 1440·900·600px에서 넘침 검사했다. PR 필수 CI 5개 통과. 운영 배포 `done`, 운영 `/admin/` 진입 JS·CSS가 병합된 dist와 SHA-256까지 일치.
- **검증하지 않은 것**: 운영 로그인 후 화면, 새 컬렉션 화면과 600px 다크의 browser 확인.
- **넣지 않은 것**: 삭제된 행 접힘, 숫자 rolling, skeleton→내용 교차 페이드, 토스트 swipe, 화면 안쪽 `Tabs` 슬라이드.

## 14. 2026-11-15 로딩·토스트 통일과 조회 최적화(`ui-loading-toast`)

기록일: 2026-11-15 KST. 소유자가 스켈레톤과 로딩 중 끊김, 토스트 통일(중앙 하단), 그리고 검색·불러오기가 전반적으로 느리다는 점을 지적했다. [PR #146](https://github.com/yakisoba0728/PgBase/pull/146)을 squash 병합했다(main `cd244c33`). `ui/admin`과 `internal/query`, `internal/api`가 바뀌었고 schema는 67 그대로다.

### 측정한 것

- **운영 요청 지연**: 서버 안에서는 `/health/live`가 1ms 미만인데, 한국에서 운영 주소로는 연결이 열린 상태에서 0.47~0.49초, 첫 연결은 1.4초 이상이었다. Cloudflare가 한국 접속을 LAX 지점으로 받고 서버 쪽은 HKG 지점이 잡힌다. 요청 하나의 지연은 코드로 줄일 수 없어 요청 횟수를 줄이는 쪽으로 대응했다.
- **대량 데이터(일회용 PostgreSQL 17, 50만 행)**: 기본 첫 페이지 약 20ms, cursor 깊은 페이지 17~26ms, 로그·사용자 검색 1ms 미만으로 문제없었다. 느린 것은 레코드 텍스트 검색 1.3초(페이지 650ms + count 650ms)와 요청당 DB 왕복 수(레코드 첫 화면 약 19, 다중 관계 필드가 있으면 약 41)였다.

### 바뀐 것

- **토스트**: guest 화면·앱·modal 안 모두 화면 하단 중앙. `success`·`info`·`danger` 세 tone과 아이콘, 3줄까지 줄바꿈. `toast()`의 기본 tone이 `success`가 됐다. 문구를 "…을 저장했습니다" / "…하지 못했습니다" 형태로 맞추고 중복 i18n key를 합쳤다.
- **로딩**: `useHeld`와 `QueryView`가 같은 대상을 다시 불러올 때 이전 내용을 흐리게 유지하고 진행 줄을 보인다(key 변경·reset·새로 고침 모두). 대상이 바뀌면 이전 내용을 버린다. `MigrationView`의 `keepPreviousData`가 다른 이전 작업의 상태를 보여 주던 결함도 이것으로 고쳤다. 스켈레톤은 150ms 뒤에 나타나고 실제 화면 크기에 맞췄다(`sections`·`facts`·`pane` variant 추가). 화면 chunk는 nav hover/focus와 idle에 미리 받는다(`app/screens.ts`).
- **요청 횟수**: cache 정책을 `app/queries.ts` 한 곳에 뒀다(목록 30초, catalog 5분, 모든 쓰기 뒤 `markStale`). cold load는 session·catalog·chunk가 동시에 출발한다(`app/prefetch.ts`). `files=true`는 file 필드가 있는 컬렉션에서만 보낸다. 레코드 수정 응답을 필터·정렬 없는 목록에 제자리 반영한다. 썸네일 token은 만료 30초 전까지 재사용한다.
- **조회**: 첫 페이지에 결과가 다 들어오면 total count를 생략한다(`offset + len(items)`, 같은 snapshot). 목록 total의 `COUNT(DISTINCT id)`는 relation 정렬 join이 없으면 `DISTINCT`를 뺐다. hydration은 16행 probe 뒤 byte 예산 안에서 나머지를 한 번에 가져온다(다중 관계 200행: root·hydration 26개 이상 → read kernel 5개). 리터럴이 오른쪽인 `~`/`!~`는 `col [NOT] LIKE $n ESCAPE '\'`로 컴파일한다.
- **응답 압축**: `internal/api/compression.go`. JSON·text·JS·SVG, 1KB 이상, gzip 수용 client만. HEAD, Range/206, 204/304, `Content-Encoding`·`Content-Disposition`이 있는 응답, `text/event-stream`은 건드리지 않는다. ETag는 바꾸지 않는다.

### 사용자가 알아야 할 동작 변화

- 다른 탭이나 다른 client가 바꾼 내용은 목록 최대 30초, 컬렉션 catalog 최대 5분 늦게 보일 수 있다. 새로 고침 버튼은 즉시 다시 받고, 없는 컬렉션 이름은 "없음"을 보이기 전에 catalog를 한 번 더 받는다.
- PocketBase 호환 목록은 이제 페이지를 먼저 읽고 필요할 때만 count한다. 첫 페이지에서 count 오류보다 읽기 오류가 먼저 나올 수 있다.
- 압축 대상 응답에는 `Vary: Accept-Encoding`이 붙는다(wire golden 2개 갱신).

### 검증한 것과 방법

- UI unit 74파일/403 tests, 깨끗한 build와 dist 일치, `go test ./...`, 로컬 backend 대상 browser suite 23 통과·1 opt-in skip.
- 요청마다 500ms 지연을 건 Playwright 캡처로 성공 토스트, 필터 변경, 로그 새로 고침, 컬렉션 전환을 확인했다.
- 로컬 통합 suite는 query·api·recordops·filestore가 통과했고, backup·복원 테스트는 로컬에 `pg_dump`가 없어 실패, S3 테스트는 skip됐다. PR의 필수 CI 5개(PostgreSQL integration 17.9 포함)는 통과했다.
- 운영 배포 `done`, 운영 `/admin/` 진입 자산 7개가 병합된 dist와 SHA-256까지 일치, `/health/ready` 200.

### 검증하지 않은 것

- 운영 로그인 후 화면, 운영 응답의 gzip 적용(1KB 미만 응답으로만 확인), 배포 전 서버 dump.
- danger 토스트, pane·대화상자 위 토스트, 모바일 토스트의 실제 모습. onboarding browser suite.
- 스켈레톤과 실제 화면의 pixel 단위 일치(CSS 계산으로만 맞춤).

### 하지 않은 것과 남은 결정

- **Cloudflare 경로**: proxy를 끄고 DNS만 쓰거나, 유료 plan 또는 서버 이전. 운영 설정이라 소유자 결정. 고치기 전에는 요청 하나가 약 0.5초다.
- **컬렉션 텍스트 필드 trigram index**: `LIKE` 컴파일로 index가 쓰일 수 있게만 했고 index는 없다. 대량 검색은 아직 빨라지지 않았다. migration, 쓰기 비용, disk(50만 행 기준 필드당 50~100MB)가 따른다. generic plan에서 index 사용 여부는 측정 두 건의 결과가 달라 index를 넣을 때 다시 확인한다.
- **schema 고정의 `FOR SHARE`**: 읽기 transaction마다 XID와 WAL을 만든다. advisory lock으로 바꾸는 것은 설계 결정이 필요해 손대지 않았다. PR #148에서 record 읽기(`List`·`ListPocketBase`·`Get`)가 소유한 transaction은 `synchronous_commit=off`로 commit해 WAL flush 대기만 없앴다. XID·WAL 생성과 잠금 자체는 그대로다.
- **PocketBase 호환 offset 목록의 전체 count**, **썸네일 token 일괄 발급 endpoint**, **`files=true`의 서버 쪽 단축**(결과가 달라질 수 있어 UI 쪽만 처리).
- **UI 배치**: 손보지 않았다. 후보는 모바일에서 저장 버튼 줄의 줄바꿈, session 확인 전 boot 스켈레톤이 shell 모양이 아닌 것.

## 15. 2026-11-17 플랫폼 강화 병합(`refactor/independent-platform-20261116`)

기록일: 2026-11-17 KST. main `8f551de4`(schema 67)에서 분기한 [PR #148](https://github.com/yakisoba0728/PgBase/pull/148)을 squash 병합했다(main `d64c729f`, schema 69). 같은 날 운영에 배포했다.

- **변경**: system migration `000068`(realtime 대기열을 outbox transaction 안에서 채움)·`000069`(중단된 객체 쓰기의 삭제 의도를 쓰기 전에 보존). 백업 압축 해제 크기 제한, 관리자 TOTP 6자리 검증, OIDC token 시각·키 제약, OAuth avatar redirect 제한, 메일 템플릿 escape. SDK(TypeScript·Dart)와 관리자 UI의 결과를 요청한 세션에 묶음. 목록 조회 할당 약 53% 감소. qualification용 workflow와 부하 테스트 추가.
- **부하 gate**: 이전 후보 `89e883fc`는 200 RPS × 600초에서 p99 588ms로 실패했다(기준 250ms). `pg_stat_statements`로 보니 읽기 요청의 `FOR SHARE` 고정이 XID와 WAL을 만들어 읽기 commit마다 fsync를 기다리고 있었다. record 읽기(`List`·`ListPocketBase`·`Get`)가 소유한 transaction을 `synchronous_commit=off`로 commit하게 했다. 잠금, 쓰기, 호출자 transaction 안의 읽기는 그대로다.
- **측정**: 로컬(PostgreSQL 17.9 Docker, 200 RPS × 30초, 원본·수정본 교대 10쌍)에서 실행당 WAL sync 약 12,300 → 8,100, p99는 9쌍에서 수정본이 낮았다(중앙값 70ms → 58ms). CI [run 44053449983](https://github.com/yakisoba0728/PgBase/actions/runs/44053449983)에서 15개 job 통과, p99 13.2ms.
- **검증**: 단위 테스트 전체, `recordops`·`query`·`database`·`recordaccess` 통합 테스트, 읽기 commit 범위를 확인하는 통합 테스트 추가. 병합 후 main push CI(Backend·Frontend·Security)가 통과했다. 병합 commit의 tree는 전체 qualification을 통과한 PR head `a3ac4b5d`와 같다.
- **정리**: PR에서 증거·과정 문서 862개(약 29MB)를 지웠다. 원본은 commit `3c163037`에 남아 있다. 보조 원격 브랜치 4개를 지웠다.

- **운영 배포**(2026-11-17T10:50–10:52Z, `https://pgbase.yaki.kr`): 사전 점검(앱 healthy, 67/67, doctor 통과) → 서버에서 `d64c729f` 후보 이미지 빌드와 이전 이미지 `pgbase-rollback:cd244c33` 태그 → 앱 정지 → DB dump(1,285,053 bytes)·파일 archive를 `/etc/dokploy/backups/pgbase/20261117T105028Z-hardening`에 저장 → 격리된 PostgreSQL에 복원해 후보 이미지로 `migrate up`(68·69 적용, 69/69·dirty=false, doctor 통과, 건수 일치) → Dokploy `compose.deploy` deployment `VhpSigLR47xTP_3szBatk` done(57초) → 사후 검증. 배포 commit `d64c729f`, 운영 69/69·dirty=false, doctor 통과, 관리자·사용자·레코드 건수와 `PGBASE_*` 환경·파일 checksum 보존, 배포 바이너리와 준비 이미지 바이너리 일치, PostgreSQL 17.12, `/health/live`·`/health/ready`·`/admin/` 200, 세션 없는 `/api/admin/session` 401, 미등록 경로 404, 진입 JS·CSS가 commit된 dist와 SHA-256 일치. 중단은 약 1분 40초였다.
- **릴리스**: main `57507741`(배포 commit `d64c729f`에 문서만 더함)에 tag `v0.4.0`을 만들었다. 릴리스 gate [run 44069969545](https://github.com/yakisoba0728/PgBase/actions/runs/44069969545)가 contract·e2e·복원 drill·Go unit·PostgreSQL 16.13/17.9/18.3 통합·frontend·security를 통과했고(Windows self-update는 건너뜀) 이미지 `sha256:aa5a9bf0dee12a847d44f885453949b49577235c80f71c99930407771a6b6e25`를 `v0.4.0`·`latest`로 승격했다. GitHub 릴리스 [v0.4.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.4.0)에 v0.3.1과 같은 첨부 8개를 올렸다. 운영은 이 이미지가 아닌 서버 source build다. 첨부한 attestation 서명을 따로 재검증하지는 않았다.
- **운영 초기화**: 2026-11-17T23:06–23:08Z 소유자 지시로 운영 데이터를 초기화했다: 컨테이너 제거, DB·파일 volume 삭제, 서버의 `/etc/dokploy/backups/pgbase` 백업 5개 삭제 후 main `57507741`을 빈 volume에 다시 배포(deployment `tVnKvWxa8-6nrvlipXBMS`, done). 69/69·dirty=false, doctor 통과, 관리자·사용자·컬렉션 0, `/api/admin/status`는 `setupRequired: true`, health 200. 첫 배포 때 만든 `…-hardening` 백업도 함께 지웠으므로 초기화 이전 데이터(관리자 1, 사용자 0, 파일 0)로 돌아갈 수 없다.

하지 않은 것과 한계:

- 패키지(npm/pub.dev) 공개.
- 운영 첫 관리자 생성과 설정 재입력(소유자 작업). 운영에서 로그인 후 화면·CRUD·realtime·jobs·파일 동작 확인. 운영 백업. 세션 기록에 노출된 Dokploy API key 교체.
- 부하 gate 통과는 1회 실행이다. 실패한 run과 호스트 fsync 속도를 비교하지 않아 수정 효과와 호스트 차이가 섞여 있다.
- 쓰기 요청당 WAL flush 약 2.5회는 그대로다.
- 목록 조회 할당 최적화 측정에서 일부 p99가 올랐다(동시 1 목록 5.3ms → 36.0ms 등). 읽기 commit 수정 뒤에 다시 재지 않았다.
- CodeQL 25건의 분류와 이미지 의존성 30건은 검토하지 않았다.

## 16. 2026-11-18 관리자 UI 전체 화면 점검(`fix/admin-ui-audit`)

기록일: 2026-11-18 KST. 소유자가 setup 화면의 파일 입력이 깨진 것을 보고 "이런 자잘한 것이 많다"고 했다. 그 한 건을 [PR #151](https://github.com/yakisoba0728/PgBase/pull/151)로 고친 뒤 전체 화면을 점검해 [PR #153](https://github.com/yakisoba0728/PgBase/pull/153)으로 병합했다(main `c2872ba6`). `ui/admin`만 바꿨고 서버 API·schema 69는 그대로다.

- **방법**: 일회성 PostgreSQL 17.9와 현재 빌드로 로컬 서버를 띄우고, 14개 필드 타입을 가진 컬렉션(레코드 17건)·관계 대상·뷰·인증 컬렉션과 사용자·service token·업로드 파일을 넣었다. Playwright로 모든 route·탭·pane·대화상자를 데스크톱 1280px 다크·라이트, 모바일 390px 다크로 173장 캡처했다. 화면 묶음 4개를 따로 검토해 49건(중복 제거 약 45건)을 원인 위치와 함께 모았고, 파일이 겹치지 않게 넷으로 나눠 고쳤다.
- **공통**: `:lang(ko)`에 `word-break: keep-all`. pane header와 body의 왼쪽 패딩 통일, pane footer 버튼 높이 통일. 비활성 주 버튼은 비활성 보조 버튼과 같은 모양(라이트 테마에서 흰 글자가 읽히지 않던 문제). `.tabs`·`.page-tabs`·설정 섹션 줄은 가로 스크롤과 끝 fade. `Popover`는 아래 공간이 모자라면 위로 연다. 짧은 시각 형식은 올해가 아닐 때만 2자리 연도를 붙인다. `.form`·`.auth-form`의 grid 열을 `minmax(0, 1fr)`로 고정해 넓은 자식이 폼을 넓히지 않는다.
- **레코드**: 허용 값이 있는 다중 선택을 네이티브 `<select multiple>` 대신 `Checkbox` 묶음으로, 줄바꿈이 있는 text를 textarea로. 파일 행의 이름 칸이 남는 폭을 차지하고, 업로드 progress는 `.progress-bar`. 숫자 열의 빈 값 오른쪽 정렬, hover 시 id가 복사 버튼 앞에서 말줄임, 599px 이하 id 열 140px.
- **schema·API·규칙**: 위험 구역을 다른 section과 같은 구조로. 목록이 760px보다 좁으면 flag 칸을 접고 상태 칸을 내용 폭으로 해 관계 대상이 다 보인다. 필드 개수에 잠긴 행 포함, 기본값 placeholder를 타입에 맞춤. API 경로는 `/` 뒤에서 줄바꿈, 규칙 값은 표현식일 때만 mono. 모바일 규칙 화면의 접근 모드 라벨 nowrap.
- **인증·시스템·운영**: 다단계 인증 규칙 칸을 한 줄 전체로, 메일 탭 폭 통일, 토큰 탭 표를 `TableScroll`로. 사용자 목록 id 칸 120px 말줄임, 머리글 `ID`, 숫자 열 머리글 정렬. 프로필 비밀번호 section 설명 위치. 저장소의 "로컬 디스크"에서 mono 제거. logs 통계 줄바꿈과 요청 칸 최소 폭 260px, 상태 필터는 검증된 값만 사용(`?status=2xx`가 "2xxxx"로 표시되던 문제). jobs 일정은 `@every`를 시간·분으로 표기하고(`ops.jobs.everyHours` 추가, 쓰이지 않게 된 `ops.jobs.never` 삭제) 빈 값은 "–".
- **검증**: `npm run typecheck`, `npm test`(78파일/459 tests), 깨끗한 build, `go test ./ui/admin/ ./internal/repositorypolicy/`. 수정 뒤 같은 캡처를 다시 찍어 전후를 비교했고, 회귀 6건(연도 추가로 넓어진 시각 열, 너무 좁아진 logs 요청 칸, fade 없이 잘린 `.tabs`, 활성처럼 보이는 비활성 주 버튼, 복사 버튼 옆으로 비치는 코드, 여전히 잘리던 관계 대상)을 고친 뒤 세 번째·네 번째 캡처로 확인했다. PR 필수 CI 5개와 main push CI(Backend·Frontend·Security) 통과.
- **audit gate**([PR #152](https://github.com/yakisoba0728/PgBase/pull/152), 소유자 결정): picomatch GHSA-fc5q-39xc-vjpf(high)가 `<=4.0.7`, 즉 최신 버전까지 해당해 패치가 없다. `vite`·`vitest` → `tinyglobby` 경로로만 들어오고 배포물에는 없다. 필수 `audit`이 모든 PR에서 실패해 gate를 `npm audit --omit=dev --audit-level=high`로 바꾸고, 전체 audit은 workflow 경고로 남겼다. 빌드·테스트 도구의 high 권고는 더 이상 병합을 막지 않는다.
- **운영 배포**(2026-11-18T00:36–00:37Z): UI와 CI 설정만 바뀌어 migration이 없다. 사전 점검(앱 healthy, 69/69, doctor 통과, 관리자·사용자·컬렉션 0) 뒤 Dokploy `compose.deploy` deployment `EwTLVfPE0j_Zh-fU_YuRo` done(34초). 배포 commit `c2872ba6`, 69/69·dirty=false, doctor 통과, `/health/live`·`/health/ready`·`/admin/` 200, 세션 없는 `/api/admin/session` 401, 미등록 경로 404, 진입 JS·CSS가 commit된 dist와 SHA-256 일치. 운영에 데이터가 없어 배포 전 백업은 뜨지 않았다. `/api/admin/status`는 여전히 `setupRequired: true`다.

하지 않은 것과 한계:

- 네이티브 `datetime-local` 입력은 그대로다. 캡처에서 `mm/dd/yyyy`로 보였지만 이 표기는 앱이 아니라 브라우저 로케일을 따른다.
- 화면 쪽 email·URL·필수 검증은 넣지 않았다. 서버가 첫 실패 필드 하나만 돌려줘 오류가 한 번에 하나씩만 보인다.
- 모바일 표의 보조 열 숨기기, jobs pane 옆 목록 눌림과 그 상태의 logs 필터 쌓임, 라이트 테마 비활성 danger 버튼의 낮은 대비.
- Safari·Firefox, 데이터가 있는 백업 목록(점검 서버에 `pg_dump` 없음), setup 화면, 모바일 overlay, 운영 로그인 후 화면은 확인하지 않았다. 마지막 수정(schema 행 폭) 뒤의 전체 전후 비교는 해당 화면만 직접 봤다.
- `internal/filestore`의 `TestUploadPublishAuthorizationDeleteAndCleanup/queued_storage_transition_does_not_deadlock_upload_publication`가 PR #151 CI에서 한 번 실패했다(재실행 통과). 원인은 조사하지 않았다.

## 17. 2026-11-18 간헐 실패 test 두 건과 미룬 UI 항목(`fix/admin-ui-deferred`)

기록일: 2026-11-18 KST. §16에서 남긴 간헐 실패와 미룬 UI 항목을 처리해 main `df18bfe3`을 운영에 배포했다. 제품 코드는 `ui/admin`만 바뀌었고 서버 API·schema 69는 그대로다.

- **`internal/filestore` 간헐 실패**([PR #155](https://github.com/yakisoba0728/PgBase/pull/155)): 교착이 아니었다. 실패 당시 반환된 오류는 test가 기대하는 `ErrStorageConflict`였고 하위 test 전체가 0.40초였다. 거부된 업로드는 반환 전에 `failUpload`로 정리하는데 이 정리는 `database.cleanupTimeout`(1초)까지 쓸 수 있다. test는 250ms만 기다렸다. 대기를 5초로 늘렸다. 실제 교착은 반환하지 않으므로 여전히 잡힌다. 로컬(PostgreSQL 17.9, `-race`)에서는 CPU 부하를 걸어도 19–27ms라 느린 경우를 재현하지 못했다. 진단 근거는 CI 로그와 코드 경로다.
- **`internal/cli` watch 간헐 실패**([PR #156](https://github.com/yakisoba0728/PgBase/pull/156)): `TestJavaScriptWatchKeepsValidGenerationAndDoesNotRunMigrations`가 main push에서 한 번 실패했다. watcher는 새 generation의 서버를 먼저 띄우고(`javascript_watch.go:112`) 그 뒤에 `JavaScript generation … running`을 출력한다(`:125`). test는 새 응답을 보자마자 stdout을 한 번만 읽었다. 4초 안에서 다시 읽도록 바꿨고 검증 내용(상태 줄 2개)은 같다. 자연 재현은 90회 0건이었다. 상태 줄 앞에 500ms 지연을 임시로 넣으면 기존 test는 5/5 실패, 수정본은 5/5 통과했다. PR 단계 통합 검사는 `internal/cli`를 돌리지 않는다.
- **미룬 UI 항목**([PR #157](https://github.com/yakisoba0728/PgBase/pull/157)), 5개 중 4개:
  - 레코드 편집기가 저장 전에 필수·email·URL을 검사해 기존 `validation.*` 문구를 필드 아래에 표시한다. 필드를 고치면 그 오류가 지워진다. 서버보다 엄격하지 않게 했다: 서버가 채우는 필드(boolean, system, default, autogenerate)는 생성 시 필수로 보지 않고, 필수 text를 수정에서 `""`로 비우는 것과 필수 JSON의 null은 서버가 받으므로 막지 않는다.
  - 599px 이하 사용자 목록은 이메일과 상태만 남기고, 이메일이 남는 폭에서 말줄임한다.
  - 599px 이하 logs 목록은 소요 시간과 attributes를 숨기고 요청 칸 최소 폭을 200px로 한다(데스크톱 260px 그대로).
  - jobs 목록을 size container로 만들었다. 720px 이하(pane 열림 또는 휴대폰)에서 일정·시간대·다음 실행을 숨기고 이름이 남는 폭을 쓰며 마지막 결과가 시각 아래 줄로 내려간다. 480px 이하에서는 이름과 상태만 남는다.
  - 비활성 danger 버튼은 비활성 보조 버튼 모양을 쓴다.
- **검증**: `npm run typecheck`, `npm test`(78파일/460 tests), 깨끗한 build. 일회성 PostgreSQL 17.9와 해당 빌드의 로컬 서버를 1280px 다크·라이트와 390px로 렌더링했다. 검증 오류가 뜨는 동안 레코드 요청 0건, 유효한 레코드는 저장. 첫 수정본은 실제 길이의 내용에서 두 목록이 여전히 넘쳤다(사용자 436px, pane 옆 jobs 876px). 추가 commit 뒤 사용자 390=390, pane 옆 jobs 519=519, 휴대폰 jobs 390=390, pane을 닫은 1280px은 6개 열 그대로다. 실행 이력이 있는 job은 API 응답을 stub해 확인했고, busy danger 버튼은 복제한 버튼에 `aria-busy`를 붙여 확인했다.
- **운영 배포**(2026-11-18T11:03–11:04Z): 사전 점검(앱 healthy, `c2872ba6`, 69/69, doctor 통과, 관리자 1·사용자 0·컬렉션 0) 뒤 Dokploy deployment `YdD8IuTr2pKJfgaPM2RxR` done(33초). 배포 commit `df18bfe3`, 69/69·dirty=false, migrate 종료 코드 0, doctor 통과, `/health/live`·`/health/ready`·`/admin/` 200, 진입 JS·CSS 파일 이름이 commit된 dist와 일치. 관리자·사용자·컬렉션 수는 배포 전후 같다. UI와 test만 바뀌어 배포 전 백업은 뜨지 않았다. 사전 점검에서 관리자가 1명이라 운영은 더 이상 setup 대기 상태가 아니다.
- **정리**: PR이 병합된 원격 브랜치 8개를 지웠다. 원격에는 `main`만 있다.

하지 않은 것과 한계:

- 날짜·시간 입력은 그대로다. 이미 `.field-control` 모양의 `datetime-local`에 UTC 표시가 붙어 있고, 입력란 안의 표기는 브라우저 로케일을 따른다. 바꾸려면 자체 위젯이 필요하다.
- 휴대폰 logs 목록은 시각·상태 열이 폭을 먼저 차지해 요청 칸이 처음에는 일부만 보인다. pane을 닫은 1280px jobs 목록은 마지막 결과 문구가 길면 가로 스크롤이 생긴다. 둘 다 이전과 같은 동작이다.
- PR #157 CI에서 `PostgreSQL integration / 17.9`가 한 번 실패했다(재실행 통과). CI의 PostgreSQL에서 backend 하나가 `exit code 2`로 끝나 서버가 재초기화됐고, 이후 test가 `the database system is in recovery mode`로 실패했다. 어떤 test가 원인인지는 찾지 못했다. 이 PR은 `ui/admin`만 바꾼다.
- 운영에 로그인해 바뀐 화면을 직접 확인하지 않았다. Safari·Firefox도 확인하지 않았다.
- v0.4.0 이후의 UI 수정(#151, #153, #157)은 main과 운영에 있지만 릴리스 tag가 없다.

## 18. 2026-11-19 요청 로그·jobs·감사 지적 수정과 관리자 UI 추가(PR #159–#164, #166)

기록일: 2026-11-19 KST. main `45fee799`(schema 69) 위에 PR 7개가 squash 병합돼 main이 `64512f78`이 됐다. [PR #162](https://github.com/yakisoba0728/PgBase/pull/162)가 system migration 두 개를 추가해 현재 source는 schema 71을 요구한다. 아래 검증 내용은 각 PR 본문과 commit 메시지, GitHub check 결과에서 확인한 것이다.

- **요청 로그 잡음**([PR #159](https://github.com/yakisoba0728/PgBase/pull/159), main `6a97e905`): 운영 저장 로그 대부분이 `GET /health/ready`(5초마다, 하루 약 17,000행)와 콘솔 자체 조회였다. 성공한 `/health/*`와 `/admin/`·`/api/admin/*`의 `GET`/`HEAD`는 저장하지 않는다. 실패(4xx/5xx), 로그인, 모든 변경 요청, 데이터를 내보내는 읽기(`/api/admin/schema/export`, `/api/admin/files/{fileId}`, `/api/admin/backups/{id}`)는 계속 저장한다. stderr access log는 모든 요청을 그대로 남긴다. 운영자 입장에서 관리자가 연 화면은 더 이상 요청 로그에 남지 않는다. 기존 행은 지우지 않고 보존 기간에 따라 사라진다. 검증: router test, `scripts/test-go-unit.sh -count=1`, PostgreSQL 18.6 백업 HTTP 통합 test.
- **jobs 예약 시각**([PR #160](https://github.com/yakisoba0728/PgBase/pull/160), main `df6646ef`): worker는 PostgreSQL 시계로 due를 판단하는데 interval job은 애플리케이션 시계로 예약해, 시계 차이가 있으면 즉시 예약한 job을 잠시 가져가지 못할 수 있었다. 즉시 interval은 등록·재예약 문장의 PostgreSQL 시각, cron 첫·다음 발생은 PostgreSQL 시각과 설정 시간대로 계산한다. 완료 시 놓친 발생을 건너뛰는 동작과 retry identity·lease·generation 검사는 그대로다. 검증: 새 즉시 시각 회귀 test(수정 전 실패, 수정 후 통과), jobs 통합 package race 검사 PostgreSQL 17.9·18.6.
- **batch·복원·저장소·로그 보호**([PR #161](https://github.com/yakisoba0728/PgBase/pull/161), main `a5a27c28`): HTTP batch의 projected 응답 전체를 record transaction 안에서 준비·측정해 초과면 commit 전에 거부한다(PostgreSQL 18.6에서 초과 batch는 400과 두 쓰기 rollback, 작은 projection은 200과 commit). offline 복원은 PostgreSQL commit 결과가 불확실하면 설치한 파일을 남기고, rollback을 따로 확인한 뒤에만 지운다. S3 endpoint를 정규화하고, 원본 namespace가 활성 저장소나 진행 중 migration과 겹칠 수 있으면 정리를 미룬다(이미 queue에 있는 항목에도 적용). 요청 로그 기간 정리는 저장된 settings revision으로 fence하고 실행 중 replica는 PostgreSQL에서 설정을 갱신한다. 첫 CI에서 기존 storage lease test의 timing 경합이 드러나 backend 종료 확인을 기다리도록 고쳤다. rollout: S3 정리를 하는 worker와 요청 로그를 정리하는 replica를 모두 새 build로 올린 뒤에 새 보호를 전제로 한다.
- **감사 지적 일괄 수정**([PR #162](https://github.com/yakisoba0728/PgBase/pull/162), main `e9045acb`): 레코드·인증·백업·저장소·realtime·SQL console·extension·관리자 UI·TypeScript/Dart SDK에 걸친 전체 감사 후속이다. 304파일이 바뀌었고 `nonperformance-backend.yml`·`nonperformance-e2e.yml` workflow를 다른 workflow로 통합했다(필수 check 이름은 유지).
  - migration `000070_realtime_public_identity_lookup`: `record_outbox`에 삭제된 text ID의 최근 receipt를 찾는 index. `000071_auth_cleanup_and_token_listing`: 관리자·사용자 인증 임시 테이블의 만료·소비 시각 index와 `service_tokens`의 `(created_at DESC, id DESC)` index 두 개. 둘 다 index만 추가한다. 업그레이드는 기존 stop–migrate–start 절차(schema 69에서)를 따른다.
  - 계약 변경(`docs/public-api.md`·`docs/realtime.md` 등 기준): `GET /api/admin/service-tokens`가 `{items,nextAfter?}`(최대 64개, 최신순, `after`·`active=true`·`id=` 지원)를 돌려준다. 컬렉션 규칙 PUT은 선택적 `revision`을 받고 오래된 값이면 412 `precondition_failed`. budget 때문에 레코드가 빠질 offset 응답은 검증 오류를 돌려준다. realtime `PB_ERROR`는 일시적 DB 실패·조회 timeout에 `"retryable":true`를 붙인다. `GET /api/admin/realtime/status?queueOnly=true`가 추가됐다. 관리자 레코드 목록 `files=true`는 `fileFields`로 필드를 좁힐 수 있다. SQL console 결과가 cache에서 밀려나면 polling이 durable 실행 metadata로 대신한다. 다중 instance realtime은 같은 client의 `GET`/`POST /api/realtime`이 같은 instance로 가도록 load-balancer affinity가 필요하다.
  - 그 밖: 인증 admission·자격 증명 만료·서비스 토큰 조회, 온라인 백업 저장소 snapshot 고정과 압축 중 검증, realtime 전달의 종료·재시도·재연결 보존, `docs/upgrades.md`에 중단된 binary update 복구 절차 추가.
  - 검증: PR 필수 검사 5개 통과(commit 메시지). 로컬 PostgreSQL 18.6+MinIO, Go race, Chromium, SDK test로 바뀐 흐름을 확인했다고 commit 메시지에 적혀 있다. PR 본문은 작성 시점에 통합 Go·PostgreSQL+MinIO·Chromium 실행이 진행 중이라고 적었다.
- **#162 후속**([PR #163](https://github.com/yakisoba0728/PgBase/pull/163), main `23257b8c`): #162 병합 뒤 main push Backend가 integration vet에서 실패했다. 통합 test 두 곳을 페이지네이션 토큰 목록 시그니처로 맞추고, 한 페이지 cursor가 비고 모든 scope가 돌아오는지 확인한다. runtime artifact는 그대로다. 이 commit부터 main push CI(Backend·Frontend·Security)가 다시 모두 통과했다.
- **브랜드 마크**([PR #164](https://github.com/yakisoba0728/PgBase/pull/164), main `4df28153`): `ui/admin/src/favicon.svg`(탭 색 체계를 따름), 내비게이션과 guest 카드의 `BrandMark` 아이콘(접근 이름은 "PgBase" 그대로), README 상단 로고와 다크 변형(`docs/assets/`). favicon을 Vite `public/`이 아닌 `src/`에 둔 것은 Docker build가 `src/`만 복사하기 때문이다. 검증: `npm run typecheck`, `npm test`(473 passed), `npm run build`, `go test ./ui/admin/`. 실제 backend에 연결한 로그인·내비게이션 화면은 확인하지 않았다(PR 본문).
- **서비스 토큰 API 예시**([PR #166](https://github.com/yakisoba0728/PgBase/pull/166), main `64512f78`): 컬렉션 API 탭에 서비스 토큰 호출자 모드를 추가했다. 절대 서비스 URL, Bearer header를 넣은 복사 가능한 curl 예시, endpoint별 필요 권한을 보여준다. 사용자·guest 접근 전환은 그 호출자에만 적용된다. 검증: 관리자 UI 475 tests, production bundle build, embedded UI package test. 같은 제목의 PR #165는 병합 없이 닫혔다.
- **CI**: 일곱 PR 모두 필수 검사가 통과한 상태로 병합됐다. main push CI는 `e9045acb`의 Backend 실패(#163으로 해소)를 빼고 모두 통과했다.

하지 않은 것과 한계:

- 운영 배포 여부는 확인하지 않음. 저장소에 2026-11-19 배포 기록이 없다. 운영에 올리려면 schema 69 → 71 migration이 필요하다.
- #162의 통합 Go·PostgreSQL+MinIO·Chromium 실행 결과는 PR 본문 이후 기록이 없어 확인하지 않음.
- v0.4.0(schema 69) 이후 #151, #153, #157, #159–#164, #166이 tag 없이 main에 있다. 현재 source는 schema 71을 요구하므로 v0.4.0과 같은 schema의 패치가 아니다.

## 19. 2026-11-22 데이터 무결성·백업 복구와 의존성 통합(PR #167, #169, #182, #183), 보안 PR #184

기록일: 2026-11-22 KST. main `64512f78`(schema 71) 위에 PR 4개가 squash 병합돼 main이 `56823891`이 됐다. 네 PR 모두 migration을 추가하지 않아 schema 71 그대로다. `git describe` 기준 v0.4.0 이후 20 commit이다. 아래 내용은 각 PR 본문, commit diff, GitHub check 결과에서 확인한 것이다.

- **문서 기록**([PR #167](https://github.com/yakisoba0728/PgBase/pull/167), main `023278ca`, 2026-11-19): `TODO.md`·`docs/next-work.md`·이 문서에 §18을 기록했다. 문서만 바뀌었다.
- **setup-dart**([PR #169](https://github.com/yakisoba0728/PgBase/pull/169), main `7de9942e`, 2026-11-20): `.github/workflows/backend.yml`의 `dart-lang/setup-dart`를 1.8.1 → 1.8.2로 올린 Dependabot PR. 한 줄 변경.
- **데이터 무결성·백업 복구**([PR #182](https://github.com/yakisoba0728/PgBase/pull/182), main `a9a53f29`, 2026-11-20): 165파일 변경, migration 없음.
  - 백업·복원: live 복원 활성화, 백업 보존 정리, 파일 정리를 동시 변경에 대해 fence한다. 보존 정리는 archive를 지울 때마다 저장소·runtime settings revision을 PostgreSQL lock 아래에서 확인하고, 설정이 바뀌면 그 회차를 멈춘다. S3 저장소가 장애여도 앱과 백업 저장소 설정 화면은 계속 쓸 수 있고 지연된 복구를 background에서 재시도한다. 같은 destination의 자격 증명은 고칠 수 있다. 중단된 예약 백업은 원래 발생으로 재시도하고 이미 게시된 archive를 재사용한다. managed backup job은 30분 deadline에 1분 lease를 15초마다 갱신한다.
  - 레코드·파일: 필터 조건 삭제와 첨부 교체를 DB transaction 안에서 검사한다. cursor 페이지 크기를 직렬화된 public ID 기준으로 계산한다.
  - 그 밖: JavaScript watch는 실패한 후보를 최대 30초까지 늘어나는 간격으로 재시도한다. realtime 연결 admission 경합, 관리자 API 예시를 고쳤다. 내장 관리자 UI와 TypeScript dist를 다시 빌드했다.
  - 계약 추가(`docs/public-api.md`·`docs/local-jobs.md`·`docs/dart-sdk.md` 기준): 관리자 레코드 DELETE `?matchFilter=`와 관리자 batch delete의 `matchFilter`(잠근 행이 더 이상 맞지 않으면 412 `precondition_failed`, batch 전체 rollback). batch PATCH의 `{"$file":"…","$replaces":"<현재 file UUID>"}`(불일치 412). TypeScript·Dart SDK의 ETag 반환 mutation과 TypeScript `createJSON`·`updateJSON`이 `enrichmentFailed`를 노출한다. 예약 백업과 jobs 일정은 cron식과 분리된 명시적 IANA 시간대를 쓰고, 기존 `Local`·inline 시간대 일정은 편집 전까지 이전 해석을 유지한다. `docs/openapi.routes.json`의 metrics route에 `metricsBearer` 보안 표기가 붙었다.
  - 배포 구성: `deployments/docker-compose.yml`과 `deployments/dokploy/compose.yml`이 파일 이전용 scratch volume을 만들고 `PGBASE_FILES_MIGRATION_SCRATCH_DIRECTORY`로 넘긴다. 직접 만든 container는 이 변수를 쓰기 가능한 mount로 지정할 수 있다. 웹 복원 전에는 이전 build를 포함한 다른 instance를 멈추고, 재시작 전에 활성화된 대상을 가리키게 해야 한다(PR 본문).
  - `docs/next-work.md`의 `internal/cli` watch flake 행과 관리자 UI 추가 항목 행을 이 PR이 작업 실행 이력·브라우저 E2E 두 행으로 바꿨다.
  - 검증(PR 본문): Go unit, integration tag vet, PostgreSQL 18.6+MinIO 통합 전체(51 package 통과, skip 0). 보존·백업 복구·managed restore·저장소 이전 race test, 17 MiB 객체를 MinIO로 옮겼다 되돌림. 관리자 UI 483, Chromium E2E 26, Firefox·WebKit smoke 12, TypeScript SDK 126·Dart SDK 146과 live HTTP conformance. PR 필수 검사 5개 통과.
- **의존성 통합**([PR #183](https://github.com/yakisoba0728/PgBase/pull/183), main `56823891`, 2026-11-20): Dependabot #171–#177, #180, #181을 묶었다. Node 24.22.3(Docker frontend 단계, Backend·Frontend·E2E·Security workflow), Tiptap 3.34.0, Playwright 1.65.1, jsdom 31.0.1, `@vitejs/plugin-react` 6.3.0, `@testing-library/user-event` 14.6.12, AWS SDK 모듈 일괄(`aws-sdk-go-v2` 1.48.0, credentials 1.21.1, config 1.33.19, s3 1.114.10), Prometheus common 0.74.0, 내장 관리자 bundle 재빌드. migration 없음. 검증(PR 본문): Node 24.22.3에서 깨끗한 npm install·관리자 UI 483·내장 bundle byte 단위 일치, Chromium E2E 26, Go module verify와 백업·저장소·metrics test, PostgreSQL 18.6+MinIO 통합. PR 필수 검사 5개 통과.
- **닫힌 Dependabot PR**: #168, #170–#181은 모두 병합 없이 닫혔다(2026-11-20). #171–#177·#180·#181은 #183 병합 직후 닫혔고, #178(credentials 1.21.1)·#179(`aws-sdk-go-v2` 1.48.0)은 그보다 먼저 닫혔지만 같은 버전이 #183으로 main `go.mod`에 들어갔다. #168(`deployments/Dockerfile`·`release-phase.Dockerfile`의 golang 1.26.11 → 1.27.4)과 #170(같은 두 파일의 postgres16·postgres17 client 단계 이미지를 postgres 18.6으로)은 main에 반영되지 않았다. 현재 main은 golang 1.26.11, postgres 16.16·17.12·18.7 단계 그대로다. 닫은 사유는 PR에 적혀 있지 않다.
- **CI**: main push CI(Backend·Frontend·Security)는 `7de9942e`·`a9a53f29`·`56823891` 모두 통과했다.
- **열린 보안 PR**([PR #184](https://github.com/yakisoba0728/PgBase/pull/184), 브랜치 `fix/security-audit-20261122`): 이 기록 시점에 열려 있고 병합되지 않았다. 이 문서 변경도 그 PR에 함께 실린다. 병합 여부와 병합 commit은 이 기록에 없다.
  - 내용(PR 본문): realtime relation 필드와 인증·공개 auth 레코드 응답에 대상 view 권한을 적용하고 realtime envelope에 불변 대상 identity를 남긴다. 사용자·관리자 비밀번호 재설정 token 자격을 hashing 전에 검사하고 자격 증명 변경과 함께 원자적으로 소비한다. 인증 확인·email 변경 메일 발송 용량을 PostgreSQL에서 예약한다(actor·수신자마다 15분에 5회, 목적별 60초 cooldown). 관리자 TOTP counter를 저장하고 session transaction 안에서 소비한다. 저장소 작업 admission을 소유자가 끝날 때까지 유지한다.
  - 업그레이드: system migration `000072_admin_totp_counters`가 `pgbase_meta.admin_totp.last_counter`(bigint, 0 이상)를 추가한다. 병합되면 source는 schema 72를 요구하고, 문서화된 stop–migrate–start 절차가 필요하다. 1회 사용 보장을 위해 로그인을 처리하는 모든 instance가 새 binary여야 한다(`docs/upgrades.md`).
  - 검증: 최신 commit `8666bbd3`에서 PR CI Backend·Frontend·Security와 필수 검사 5개가 통과했다. Full source qualification과 Nonperformance source qualification은 PR에서 skipped였다. 로컬 검증은 PR 본문에 Go 1.26.11·PostgreSQL 17.9로 적혀 있다.
- **저장소 점검**(2026-11-22): 열린 issue 0, 열린 Dependabot 경고 0. `main`에는 classic branch protection이 없지만(protection API 404), repository ruleset "Reviewed main with required CI"가 active로 PR, 필수 검사 5개(Go unit·Observability artifacts·PostgreSQL integration / 17.9·test·audit, strict), 삭제·non-fast-forward 금지를 요구한다. code-scanning alerts API는 "no analysis found"를 돌려줬다.

하지 않은 것과 한계:

- 운영 배포 여부는 확인하지 않음. 저장소의 마지막 배포 기록은 2026-11-18 `df18bfe3`(schema 69)이다. 운영에 올리려면 schema 69 → 71(#184 병합 후라면 72) migration이 필요하다.
- §15 이후 남아 있는 CodeQL 25건 분류는 code-scanning API가 분석을 돌려주지 않아 이 방법으로 재확인하지 못했다. 이미지 의존성 30건도 다시 보지 않았다.
- #168·#170의 이미지 갱신을 따로 검토하거나 적용하지 않았다.
- #182·#183의 PR 본문 검증 중 필수 검사 밖의 항목(통합 전체, 브라우저, SDK)은 GitHub check로 다시 확인하지 않았다.
- `migrations/system`의 빈 번호 44, 46, 47, 49, 53은 이유를 확인하지 않았다.
- v0.4.0(schema 69) 이후 20 commit이 tag 없이 main에 있다.

## 20. 2026-11-22 (2차) 보안 수정(PR #184), 성능 개선(PR #185–#189, #191), 보안 통합(PR #192), 감사 결정 항목(PR #193)

기록일: 2026-11-22 KST(같은 날 두 번째 기록). main `56823891`(schema 71) 위에 PR 8개가 2026-11-22 04:09–13:24 KST에 squash 병합돼 main이 `6203cf15`가 됐고(병합 순서 #184, #185, #186, #187, #189, #188, #191, #192), 이어서 [PR #193](https://github.com/yakisoba0728/PgBase/pull/193)이 병합돼 main이 `2dbe772a`이 됐다. §19가 "열려 있다"고 적은 #184가 병합돼 source는 schema 72를 요구한다. 나머지 PR은 migration이 없다. v0.4.0 이후 29 commit이다. 아래 내용은 각 PR 본문, commit diff·메시지, GitHub check·run 결과, 로컬 QA에서 확인한 것이다.

- **보안 수정**([PR #184](https://github.com/yakisoba0728/PgBase/pull/184), main `8b86e9d8`): §19에 적은 내용으로 병합됐다. §19 기록(최신 commit `8666bbd3`) 뒤에 두 commit이 더 실렸다. `30ee6512`는 §19 문서 기록이고, 마지막 commit `83e228ac`는 수신자 단위 메일 한도를 목적·auth 컬렉션별로 한정해 email 변경 요청이나 다른 auth 컬렉션의 계정이 주소 소유자의 인증 메일 용량을 쓰지 못하게 하고, 권한 확인을 거친 auth 레코드 읽기를 공용 직렬화 재시도로 감쌌다. 메일 한도는 actor마다 목적 전체에서, 수신자마다 목적·auth 컬렉션별로 15분에 5회이고 목적별 60초 cooldown이 있다(PR 본문). system migration `000072_admin_totp_counters`(`admin_totp.last_counter`)로 schema 72. 업그레이드는 stop–migrate–start이며 1회 사용 보장을 위해 로그인을 처리하는 모든 instance가 새 binary여야 한다(`docs/upgrades.md`). 검증(PR 본문): Go 1.26.11·PostgreSQL 17.9에서 `internal/adminauth`·`userauth`·`migrate`·`recordops`·`query`·`realtime` 통합 전체, 관리자 TOTP 경합 연속 3회, auth 응답 batch가 1건·100건 모두 13 query. 최신 commit에서 PR CI(Backend·Frontend·Security) 통과.
- **WAL flush·index 누락 조회**([PR #185](https://github.com/yakisoba0728/PgBase/pull/185), main `fb282808`): update·delete가 public 레코드 ID를 commit마다 WAL flush를 기다리는 별도 catalog transaction에서 해석하던 것을 schema 고정 뒤 mutation transaction 안에서 해석한다(오류 순서 동일, borrowed transaction 영향 없음). `schema.Catalog`도 flush를 기다리지 않는다. 외부 ID identity 조회에 `scope_id`를 넣어 `UNIQUE (scope_id, external_id)`를 쓴다. 레코드 파일 count·목록이 `coalesce(...)` 대신 `OR`로 base·auth 열 쌍을 맞춰 partial index 두 개를 쓴다. 파일 열기 권한 확인은 읽기 snapshot 옵션과 공용 재시도로 실행한다. 요청 로그 batch는 insert와 prune을 read committed 한 transaction에서 `synchronous_commit` off로 처리하고 prune이 실패해도 batch는 남는다. outbox claim은 비동기 commit, publish commit은 동기 그대로. migration·API·wire 변경 없음. 측정(PR 본문, 45만 행 `EXPLAIN (ANALYZE, BUFFERS)`): identity 조회 약 2000 → 약 10 buffer, 파일 목록 약 12800 → 약 7. end-to-end 지연과 open-loop qualification은 측정하지 않았다. 업로드 개수 검사는 index가 없는 pending 행을 포함해 여전히 scan한다. 검증: PostgreSQL 17 container에서 `internal/recordops`·`recordidentity`·`filestore`·`observability`·`realtime`과 `pgbase`의 파일·text identity 통합 test.
- **관리자 UI 사전·JSON 파싱**([PR #186](https://github.com/yakisoba0728/PgBase/pull/186), main `d3a58a23`): 영어·한국어 사전을 별도 dynamic chunk로 나누고 활성 언어를 boot 요청과 함께 불러온다(첫 render는 정적 boot skeleton 뒤에서 기다림, 실패 시 1회 재시도 후 그 page load는 영어). 보호된 route의 session 확인도 동시에 시작한다. 응답은 모든 숫자 token이 15자리 이하·지수 없음이고 parse한 key 수가 text와 맞을 때만 `JSON.parse`를 쓰고, 그 밖은 기존 lossless parser로 처리해 결과·오류가 같다. 아이콘 package는 한 module이라 화면별로 나누지 못했다. 측정(PR 본문): 초기 load raw 817,784 → 743,375 B, gzip 243,012 → 221,724 B(boot 때 받는 한국어 사전 포함), 200행 목록 응답(약 114 KB) parse 중앙값 2.47 → 1.02 ms. 검증: `node:24.22.3`에서 typecheck, unit 531, 깨끗한 rebuild 후 `ui/admin/dist` 불변, parser 경계 test와 무작위 문서 3000개 비교, 지연 정적 서버로 첫 화면 확인. Playwright E2E는 로컬에서 돌리지 않았다.
- **정적 자산·이미지 resize**([PR #187](https://github.com/yakisoba0728/PgBase/pull/187), main `4077bf98`): 관리자 자산을 한 번 색인하고 gzip 사본(최고 압축)과 SHA-256 ETag를 처음 쓸 때 만들어 재사용한다. handler가 `Accept-Encoding`을 직접 협상하고 `Vary`를 붙이며 `If-None-Match`에 304, Range는 비압축 파일로 응답한다. `index.html`은 `no-cache`에 ETag가 붙고 hash 자산은 `immutable` 그대로. compression middleware는 이미 `Content-Encoding`이 있는 응답을 건너뛰고 `Vary`를 중복으로 붙이지 않는다. resize는 흔한 구체 이미지 타입을 `Pix`로 표본화하고 그 밖의 타입은 `At`/`Set` 경로를 유지해 출력이 byte 단위로 같다. 측정(PR 본문, 이전 방식을 benchmark 안에서 재현): 466 KB script gzip 응답 9.7–13.3 ms → 4.0–8.3 µs, 4096² NRGBA resize 691–793 ms → 30–38 ms, YCbCr 4:2:0 1.31–1.46 s → 296–337 ms. 실제 browser에서는 확인하지 않았다(PR 본문). 이 PR이 추가한 `ui/admin/static.go`를 `deployments/Dockerfile`이 복사하지 않아 이후 main의 Docker 이미지 build가 깨졌다(아래 Full source qualification, #192에서 수정).
- **realtime idle poll**([PR #189](https://github.com/yakisoba0728/PgBase/pull/189), main `7910278a`): `acl_record` lateral join을 compile된 규칙·filter SQL이 그것을 언급할 때만 붙인다(substring 검사). 한 replay snapshot 안에서 성공한 권한·규칙·식별자 읽기를 컬렉션·subject별로 재사용한다. 메시지도 checkpoint 진행도 없는 tick은 두 번째 인증을 생략한다. idle tick 왕복: 같은 컬렉션 두 topic 8 → 6, 세 topic 10 → 6, 인증 2 → 1(PR 본문). 동작 변경: 현재 레코드를 읽지 않는 정책에서, 바뀐 열 타입에 더 이상 맞지 않는 삭제 레코드 snapshot이 오류 대신 전달된다. idle tick 중의 권한·속성 변경은 같은 tick 끝이 아니라 다음 tick 시작에 반영된다. 고치지 않은 것: idle tick의 이벤트 조회 준비(기존 test가 hidden 필드 filter의 즉시 실패를 요구하고, 그 단계가 schema 변경으로 무효가 된 규칙을 찾는다).
- **읽기 경로 왕복**([PR #188](https://github.com/yakisoba0728/PgBase/pull/188), main `3ec1a555`): 사용자 인증이 session query 안에서 public 레코드 identity를 left join으로 읽고, 단건 읽기가 by-ID 문장에서 scalar subquery로 revision 열을 함께 읽으며, 관리자 인증이 session과 IP allowlist를 한 문장으로 읽는다. schema digest·컬렉션 ID map·역방향 expand index는 compile된 catalog마다 한 번, trusted proxy prefix는 settings 게시 때 한 번 계산한다. 사용자 GET 9 → 7 왕복, 관리자 인증 2 → 1(PR 본문). 동작 메모: 관리자 인증 중 DB가 실패하면, 예전에는 session 확인 성공 뒤 allowlist 확인 실패가 401이었지만 이제 한 문장의 실패로 보고된다. 검증: PostgreSQL 17에서 `internal/query`·`userauth`·`adminauth`·`runtimesettings` 통합 전체. `internal/api` 통합에서 `filestore/storage_settings.go`가 coordination 연결을 닫을 때 pgx panic이 한 번 났고(이 PR이 건드리지 않은 코드) 두 번째 실행은 통과했다. PR 본문은 이 panic을 따로 조사 중이라고 적었고, #192의 storage lease 수정이 같은 종류의 panic을 다룬다.
- **쓰기 kernel 왕복**([PR #191](https://github.com/yakisoba0728/PgBase/pull/191), main `fac12d32`): 한 쓰기 시도 안에서 사용자 권한 읽기와 규칙 읽기를 재사용한다(첫 읽기가 FOR SHARE로 잠금, 서비스 토큰 grant와 레코드 내용 검사는 매번 다시 실행). idempotency key 없는 owned repeatable-read create이고 relation 필드가 없는 컬렉션일 때만 반복 create 규칙 검사를 생략한다. audit·revision·outbox insert와 create의 owner 행·idempotency receipt를 `pgx.Batch` 하나로 보낸다(문장·순서·transaction 동일, 원래 `PgError` 반환). borrowed transaction의 사용자 쓰기 왕복 create 19 → 14, update 19 → 16, delete 28 → 24(PR 본문). `BenchmarkHotCollectionCreate` 중앙값이 약 15.4 → 약 10.8 ms였지만 실행 간 겹치고 commit fsync가 지배적이라 개선은 확립되지 않았다고 PR 본문에 적혀 있다. owned transaction의 왕복은 직접 측정하지 않았다.
- **닫힌 PR #190**([PR #190](https://github.com/yakisoba0728/PgBase/pull/190), `fix/realtime-anonymous-slots`): 익명 realtime slot 제한. 병합 없이 닫혔고 PR 댓글대로 #192에 합쳐졌다.
- **보안 통합**([PR #192](https://github.com/yakisoba0728/PgBase/pull/192), main `6203cf15`): #190(익명 realtime slot)을 합쳐 2026-11-22 13:24 KST에 병합됐다. migration 없음. 내용(PR 본문·squash commit 메시지):
  - realtime slot: 128개 중 32개를 인증 subject용으로 남긴다. 익명 stream은 전체 96, client network(IPv4 주소 또는 IPv6 /64, trusted proxy 반영)당 16, 서비스 토큰은 token당 16. 사용자당 4는 그대로. trusted proxy가 없거나 한 NAT 뒤라면 익명 client가 16개를 나눠 쓴다.
  - 이미지 decode 메모리: 추정 사용량을 프로세스 256 MiB 예산에서 예약한다. 예산 전체를 넘는 이미지는 거부하지 않고 예산 전체를 잡아 혼자 decode한다(처음에는 거부했으나 보통의 24 MP 사진이 400이 되는 문제로 바꿨다). 변형은 요청한 크기만큼만 출력 메모리를 예약한다. JPEG·PNG·WebP header를 조작해 추정을 줄이지 못하게 했다. 업로드는 요청 context까지 기다리고, 5초 넘게 기다린 변형 render는 503 `file_busy`와 `Retry-After`로 답한다.
  - 관리자 network 한도: 로그인·재설정 요청·email OTP 완료의 IPv6 bucket을 /64로 묶는다. IP allowlist는 정확한 주소 그대로.
  - 선점 계정: 미검증 계정에서 재설정을 마치면 같은 transaction에서 OAuth identity·대기 link 상태·TOTP·recovery code·MFA challenge를 지우고 비밀번호 로그인을 켠다. 검증된 계정은 그대로.
  - storage lease: 요청 취소가 다른 goroutine에서 storage coordination `pgx.Conn`을 닫아 HTTP recover 밖 panic으로 프로세스가 끝날 수 있었다. 취소는 `net.Conn`만 닫는다.
  - cursor: 비관리자의 bare relation 정렬은 anchor-only cursor를 받는다. 이미 발급된 value cursor는 만료까지 받아들인다.
  - 익명 쓰기: 익명 레코드 쓰기와 multipart batch 본문을 읽기 전에 컬렉션의 익명 접근을 검사한다. 익명 batch는 `requests` part를 먼저 보내야 하고 그 앞의 파일 part는 400 `invalid_request`. batch 안의 파일 서비스 거부는 파일 오류로 답한다(사용자·관리자가 아닌 caller의 첨부는 403 `file_access_denied`).
  - 회귀 수정: `deployments/Dockerfile`이 `ui/admin/static.go`를 복사한다(#187, commit `c7ee3428`). 요청 로그 prune에 savepoint 안의 statement timeout(남은 deadline의 절반)을 걸어 prune이 길어져도 batch가 commit된다(#185, commit `d7c14c74`).
  - 그 밖: email 발송 429가 실제 남은 시간을 `Retry-After`로 준다. 같은 secret으로 관리자 TOTP를 다시 켜도 `admin_totp.last_counter`(schema 72)를 유지한다. 읽기 전용 파일 transaction을 snapshot으로 돌린다. `tools/testskip`이 timeout된 package의 goroutine dump를 남긴다. `docs/upgrades.md`에 schema 70–72 비용과 확인 방법을 적었다.
- **감사 결정 항목**([PR #193](https://github.com/yakisoba0728/PgBase/pull/193), main `2dbe772a`): #192 뒤 소유자 결정으로 남았던 감사 항목을 권장 처리대로 반영했다. migration 없음(schema 72 그대로). 내용(PR 본문):
  - accessrule: 없는 `@request.auth.<key>`는 500 대신 익명 caller에게 NULL(`= null` 참)이고, 그 key가 없는 로그인 caller와 modifier가 붙은 key는 `= null`을 포함한 모든 비교가 거짓이다. 익명 `@request.auth.id`는 all-zero UUID 대신 NULL을 bind한다. 요청 값(`@request.query`·`headers`·`body`·`auth`·`context`)에서 온 `~`/`!~` pattern은 `%`·`_`·`\`를 escape해 문자 그대로 비교한다. 규칙 작성자가 쓴 literal과 client `filter=`는 그대로.
  - adminauth: TOTP가 켜진 관리자의 email OTP 로그인은 `otpCode`를 요구한다(password 로그인과 같은 `otp_required` 단계·1회 사용 counter).
  - userauth: OAuth start/link가 `requireCodeVerifier: true`를 받으면 맞는 `codeVerifier`로만 완료된다. 보낸 `codeVerifier`는 항상 맞아야 한다. 거부된 email OTP 완료는 컬렉션·요청 주소별 예산(`accountMaxFailures`, 이후 block 기간 429 `rate_limited`)에 쌓이고, OTP id에 주소의 keyed hash를 넣어 등록·미등록 주소가 같게 답한다.
  - backup·doctor·관리자 UI: superuser DB 역할과 non-local host로 가는 plain-http 백업 endpoint를 `pgbase doctor`(`"severity":"warning"`, `ok`·exit code 불변), 서버 log, 백업 저장소 화면에서 경고한다. 거부하지 않는다. 번들 Compose(superuser 역할, `http://minio`)는 두 경고가 모두 뜬다.
  - test: hydration 목록 test의 200,000행 fixture insert를 pool의 5초 statement timeout 밖에서 돌린다.
  - 동작 변경: `owner != @request.auth.id`가 익명에게 거짓이 된다. TOTP가 켜진 관리자의 email code를 쓰는 API client는 401 `otp_required`를 처리해야 한다. 틀린 email OTP를 반복하면 그 계정의 OTP 로그인이 block 기간(기본 15분) 막힌다. opt-in하지 않은 OAuth 흐름은 그대로이고 SDK는 아직 opt-in하지 않는다.
- **독립 검토**: #191은 병합 가능 판정. 병합된 성능 PR 검토에서 회귀 1건(정리가 deadline을 넘기면 요청 로그 batch 유실, #185)이 나와 #192에서 고쳤다. #192 검토는 병합 차단 1건과 권장 수정 2건을 냈고 모두 병합 전에 고쳤다. #193 검토는 지적 3건(첫 OTP 예산의 계정 존재 oracle, 없는 key 처리의 fail-open 두 경우)을 냈고 모두 PR 안에서 고쳤다.
- **로컬 QA**:
  - main과 v0.4.0 binary의 블랙박스 smoke 비교: #185–#189에서 회귀 없음.
  - 검토 수정 전 #192 build의 블랙박스 검사: 중단된 업로드 708건에서 panic·누수 없음. bomb PNG의 최대 RSS가 main 3.5 GB 대 약 87 MB. realtime 한도 동작 확인. 요청 로그 600/600 보존. 이 build는 #192 검토 수정 전이라 최종 병합본과 같지 않다.
  - 업그레이드: v0.4.0(schema 69) 설치를 schema 72로 올렸다. ETag가 있는 레코드 393건, 파일, session, 서비스 토큰, 관리자 TOTP가 보존됐고 migrate는 2.5초, doctor 정상. 이전 binary는 schema 72 DB에서 시작을 거부했다.
  - 로컬에서 돌리지 않은 것: 백업·복원(호스트에 `pg_dump` 없음), Playwright E2E(CI에서만).
- **측정 요약**: 사용자 GET 9 → 7 DB 왕복, 관리자 인증 2 → 1, 사용자 쓰기 create 19 → 14·update 19 → 16·delete 28 → 24, identity 조회 약 2000 → 약 10 buffer, gzip 정적 자산 응답 약 10 ms → µs 단위, 관리자 UI 초기 load gzip 21–24 KB 감소. end-to-end 지연은 측정하지 않았다.
- **CI**: 병합한 PR은 모두 필수 검사 5개를 통과했다. main push CI `7910278a`(#189, [run 44944710403](https://github.com/yakisoba0728/PgBase/actions/runs/44944710403))의 Backend `PostgreSQL integration / 17.9`에서 `internal/recordops` package가 1200.042s(race `-timeout 20m`)에 FAIL로 끝났다. 당시 `tools/testskip`이 dump를 버려 원인 test는 log에 없었고, race 실행 약 25회에서 재현되지 않아 원인은 모른다. #192부터 timeout dump가 남는다. `3ec1a555`·`fac12d32`·`6203cf15`의 main push Backend·Frontend·Security는 통과했다. `TestReadKernelPlainListRetainsOnlyEmittedRootsAndOneLookahead`는 fixture insert가 5초 statement timeout에 걸려 두 번 실패했다(#192의 PostgreSQL 18.3, #193의 16.13). fixture는 #193에서 고쳤다. #193 CI에서는 `TestManagedBackupRenewsLeaseAndRetriesAfterShutdown`(첫 heartbeat 전에 lease를 확인하는 test race)과 WebKit e2e(reload로 취소된 `/api/admin/status` fetch의 console error)도 한 번씩 실패했고, 둘 다 #193에서 test를 고쳤다.
- **Full source qualification 실패**([run 44945435525](https://github.com/yakisoba0728/PgBase/actions/runs/44945435525), workflow_dispatch, main `3ec1a555`, 2026-11-22): conclusion failure, 15개 job 중 3개 실패. (1) `security / audit`와 `browser-and-recovery / e2e`는 Docker 이미지 build가 `ui/admin/handler.go:58:16: undefined: newStaticAsset`로 실패했다. #187이 추가한 `ui/admin/static.go`를 `deployments/Dockerfile`이 복사하지 않기 때문이고, PR 필수 검사는 이미지를 build하지 않아 드러나지 않았다. 수정은 #192(commit `c7ee3428`)에 있다. (2) `backend / PostgreSQL integration / 16.13`은 `proxy.golang.org`에서 `golang.org/x/sys` v0.50.0을 받다 `INTERNAL_ERROR`로 실패했다(일시적 인프라 오류, 코드 무관). 나머지 12개 job(PostgreSQL 17.9·18.3, 17.9 `pgbase`, Go unit, macOS terminal, Windows self-update, mixed-http, source analysis 등)은 통과했다. 수정된 main에서 다시 돌린 결과는 이 기록에 없다.
- **#191의 full-qualification 라벨 검사**(run 44945430343, PR head `27ba42d8`): 같은 이미지 build 오류로 `security / audit`·`browser-and-recovery / e2e`만 실패하고 PostgreSQL 16.13·17.9·18.3, 17.9 `pgbase`, macOS terminal, Windows self-update, mixed-http, release phase artifacts, source analysis는 통과했다(`gh pr checks 191`).
- **저장소 점검**(2026-11-22 (2차)): #193 병합 시점의 최신 tag는 `v0.4.0`이었다. 2026-11-22 [v0.5.0](https://github.com/yakisoba0728/PgBase/releases/tag/v0.5.0)을 main `66d52205`(schema 72)에서 게시했다([release run 44991601606](https://github.com/yakisoba0728/PgBase/actions/runs/44991601606) gate 통과, Windows self-update는 skip, image `sha256:2ac30ba527671141b63f5e84988025deda72c0b240ec7f07033e4862063eeb37`을 `v0.5.0`·`latest`로 승격, 자산 8개 첨부). 운영은 배포하지 않았고 schema 69 그대로인지 확인하지 않았다.

하지 않은 것과 한계:

- 운영에는 배포하지 않았고 운영 상태도 확인하지 않음. 저장소의 마지막 배포 기록은 2026-11-18 `df18bfe3`(schema 69)이다. 운영에 올리려면 69 → 72 stop–migrate–start가 필요하고, 되돌릴 수 없어 먼저 백업이 필요하다. 소유자 작업이다.
- 수정된 main에서 Full source qualification을 다시 돌린 결과는 이 기록에 없다.
- `internal/recordops` 20분 timeout의 원인은 모른다.
- 성능 수치는 PR 본문과 로컬 측정이다. end-to-end 지연·부하 gate·쓰기 경로 WAL flush 횟수는 다시 측정하지 않았다(§15의 약 2.5회 수치 그대로, #185가 update·delete 앞의 동기 catalog commit 1회를 없앴다).
- 남은 보안 동작: 선점 공격자가 요청한 검증 메일을 피해자가 확인하면 공격자 자격이 유효한 채 verified가 된다. 정렬 순서로 가려진 relation 대상의 상대 순서를 추론할 수 있다. 커스텀/OIDC provider의 미검증 이메일로 계정이 생성되는 동작이 `docs/public-api.md` 서술과 다르다. 서비스 토큰의 batch 파일 첨부가 #192부터 403이며 정책 의도는 확인하지 않았다.
- 알려진 한계: SDK가 아직 `requireCodeVerifier`를 보내지 않는다. SMTP가 느리면 `otp/request` 응답 시간이 등록된 주소에서 다를 수 있다. 동시에 틀린 OTP를 보내면 예산을 code당 시도 한도만큼 넘을 수 있다. 부하 중 한 파일의 변형 동시 요청이 503 대신 500 `file_error`로 답할 수 있다. client가 끊은 요청이 500으로 기록된다. 요청 로그 prune이 계속 timeout되면 표가 경고 없이 커진다. extension API는 image-busy를 `thumbnail_failed`로 돌려준다. trusted proxy가 없으면 익명 realtime client 전체가 16개 bucket 하나를 나눠 쓴다. 업로드 대기열에 사용자별 공정성이 없다.
- 그대로인 소유자 결정: 쓰기 경로 WAL flush 계약, trigram index, Cloudflare 경로, npm/pub.dev 공개. 세부는 [다음 작업](next-work.md).
- v0.4.0(schema 69) 이후 29 commit이 tag 없이 main에 있다.

## 21. 2026-11-23 운영 업그레이드(schema 71 → 72)

기록일: 2026-11-23 KST. 운영 `https://pgbase.yaki.kr`(Dokploy Compose `pgbase-production-y2mw2x`, 단일 instance, PostgreSQL 17.12)을 main `f34fb961`로 업그레이드했다. `git diff 66d52205 f34fb961`의 서버 경로(`internal`·`cmd`·`migrations`·`deployments`·`ui`·`pgbase`·`go.mod`)는 비어 있어 서버 코드는 v0.5.0과 같다.

- **배포 전 상태**: §20까지의 기록은 운영을 2026-11-18 `df18bfe3`(schema 69)로 적었지만, Dokploy 배포 이력과 서버 점검에서 2026-11-19 main `64512f78`(schema 71) 배포가 확인됐다. 앱·DB healthy, `current=71 latest=71 dirty=false`, doctor `ok:true`, 관리자 4·사용자 2·컬렉션 3(demo 레코드 6·15·8)·준비된 파일 3, 2026-11-19 서버 백업 4개.
- **준비**(앱 실행 중): 서버에서 `f34fb961` source로 후보 image를 build했다(`schemaMin`·`schemaMax` 72). 기존 image를 `pgbase-rollback:64512f78`로 tag했다.
- **백업·격리 검증**(02:37:21Z 앱 정지): DB custom dump(292,948 bytes)·파일 archive와 checksum·컨테이너 환경을 `/etc/dokploy/backups/pgbase/20261123T023721Z-schema72-f34fb961`에 저장했다. 격리 PostgreSQL에 복원해 건수가 같음을 확인하고 후보 binary로 `migrate up`(000072 `admin_totp_counters` 적용) → 72/72, doctor `ok:true`, 건수 일치.
- **배포**: Dokploy `compose.deploy` deployment `uLGyq2Dr0esFKInD2Vd1T`, 02:37:35Z 생성 → 02:38:32Z done, commit `f34fb961`. migrate exit 0, 앱 healthy. 중단 약 1분 10초.
- **사후 검증**: 배포 commit `f34fb961`, 72/72·dirty=false, doctor `ok:true`와 `database_role_superuser` 경고 1건(#193부터 표시, compose의 DB 계정이 superuser), PostgreSQL 17.12, 관리자·사용자·파일·레코드 건수와 파일 checksum·`PGBASE_*` 환경 보존(새 compose가 추가한 `PGBASE_FILES_MIGRATION_SCRATCH_DIRECTORY`와 `migration-scratch` volume만 추가), 배포 binary가 후보 image binary와 일치(SHA-256 `9b7cebcc…f858`). 외부에서 `/health/live`·`/health/ready`·`/admin/` 200, 세션 없는 `/api/admin/session` 401, 미등록 경로 404.
- **남은 것**: 백업은 같은 서버 안에만 있다. 로그인 후 화면·CRUD·realtime·jobs·파일 동작은 확인하지 않았다. TOTP가 켜진 관리자는 첫 로그인 뒤 다음 로그인에서 새 인증 코드를 기다려야 할 수 있다. 이전 image는 schema 72를 거부하므로 롤백은 이 백업과 함께 복원해야 한다. Dokploy API key는 아직 교체하지 않았다.

## 22. 2026-11-29 schema 73(PR #199)과 통합 PR #207(schema 74), Dependabot 통합

기록일: 2026-11-29 KST. 로컬 main을 원격 `95c0a03a`로 맞춘 뒤 정리했다.

- **[PR #199](https://github.com/yakisoba0728/PgBase/pull/199)**(2026-11-24 병합, main `95c0a03a`): migration `000073`(schema 72 → 73). pending 업로드 partial index와 분리 count(450k행 EXPLAIN 약 18,000 → 11 buffer), `record_audit_events_resource_idx`·`record_audit_events_actor_idx`·`record_outbox_created_idx` 제거, 캐시된 변형 hit를 읽기 전용 query 하나로, 다운로드 coordination session 재사용, `pool_max_conns` 기본값 `2 x GOMAXPROCS + 8`(최대 64)와 doctor `database_pool_small`. main push Backend 통과.
- **[PR #207](https://github.com/yakisoba0728/PgBase/pull/207)**(rebase 병합): #198, #200–#206의 commit을 그대로 쌓았다(§TODO 2026-11-29 항목). #205의 migration `000074` `scheduled_job_runs`로 schema 74. 원래 PR #198·#200–#206은 닫혔다. 병합 뒤 main에 OTP 동시성 test의 메일 대기열 대기(`a91d8cd6`, test만 변경)를 더했고 main push Backend·Frontend·Security가 통과했다. 2026-11-29 Dependabot #222–#228은 다음 묶음 PR로 처리한다.
- **Dependabot**: #209–#221을 #207에 실어 함께 검사했고 #208은 #198이 대신한다. 관리자 UI `dist`는 새 의존성으로 다시 build했다.
- **CI**: #207 첫 실행의 `Go unit` 실패는 `TestGenerateSnapshotSourceIsDeterministicAndBuilds`가 `sum.golang.org` tile을 읽다 `INTERNAL_ERROR`를 받은 일시적 네트워크 오류였다. 병합 여부는 필수 검사 5개 결과로 판단한다.
- **운영**: schema 72 그대로이고 소유자가 잠시 종료해 두었다(`https://pgbase.yaki.kr`이 Cloudflare 530/1033). 배포·릴리스는 하지 않았다. 72 → 74는 되돌릴 수 없는 stop–migrate–start라 배포 전 백업이 필요하다.

## 23. 2026-11-29 (2차) 전체 감사와 통합 PR #230(schema 75)

기록일: 2026-11-29 KST.

- **[PR #229](https://github.com/yakisoba0728/PgBase/pull/229)**(rebase 병합, main `6b5dc5e9`): Dependabot #222–#228(postgres digest, codeql-action 4.39.5, cosign-installer 4.1.4, smithy-go, react-router 8.5.3, @types/react) 묶음과 관리자 bundle 재빌드. cosign-installer pin을 고정한 서명 계약 test도 갱신. 원래 PR은 닫음.
- **감사**: 11개 영역(auth, records, query, api, storage, schema, runtime, ops, admin-ui, sdk, product)을 에이전트가 감사하고 발견마다 별도 에이전트가 반박을 시도했다. 75건 중 73건 확인(high 6, medium 34, low 33, 검증에서 일부 심각도 조정), 2건 기각.
- **구현**: 영역별 11개 브랜치와 #26(compat all-match), #52(Dokploy provenance), #55(schema 타입 생성), #56(레코드 JSON 가져오기) 브랜치 4개를 각각 구현·독립 검토·수리했다. 검토가 막은 문제 9건(부분 수정된 immutable 판정, 413 realtime 재시도, dist 미재빌드 3건, 생성 타입의 null 허용 범위 등)은 모두 수정했다.
- **[PR #230](https://github.com/yakisoba0728/PgBase/pull/230)**: 15개 브랜치를 cherry-pick으로 쌓은 통합 브랜치(99 commit). 통합 검토에서 레코드 가져오기 chunk 크기가 새 JSON batch 상한(48 MiB + 4 KiB)을 넘는 교차 문제를 찾아 수정. migration `000075`(outbox 보존 index, 서비스 토큰 `last_used_at`, 레코드 이력 index)로 schema 75.
- **로컬 검증**: Go unit 50 package 통과, integration 5439 통과·15 skip(S3/MinIO 필요)·1 실패(`TestReadTxRelaxesCommitOnlyWhenOwned`, 로컬 검증용 DB를 `synchronous_commit=off`로 띄운 탓이며 origin/main에서도 같음). 관리자 UI 581 test, TS SDK 145 test, Dart 3.13.3 analyze·157 test 통과. 관리자 `dist`는 Node 24.22.3으로 두 번 build해 동일함을 확인.
- **참고**: 로컬 셸 umask 0002에서는 `internal/selfupdate` test가 그룹 쓰기 권한 fixture를 거부해 실패한다(CI는 022). 제품 결함 아님.
- **운영**: schema 72 그대로. #230 병합 뒤 72 → 75 stop–migrate–start로 배포한다.
