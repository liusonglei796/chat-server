package infra_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	authpb "chat_server/api/gen/auth"
	messagepb "chat_server/api/gen/message"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve caller path")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate go.mod walking up from arch_test.go")
		}
		dir = parent
	}
}

func walkNonTestGoFiles(t *testing.T, root string, dirs []string, fn func(relPath string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	fset := token.NewFileSet()
	for _, d := range dirs {
		absDir := filepath.Join(root, d)
		err := filepath.WalkDir(absDir, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			parsed, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			fn(rel, fset, parsed)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", d, err)
		}
	}
}

func TestArch_RedisBoundaryAndZeroRedisServices(t *testing.T) {
	root := repoRoot(t)
	zeroRedisPrefixes := []string{
		"app/user_service/",
		"app/group_service/",
		"app/cdc_service/",
	}

	walkNonTestGoFiles(t, root, []string{"app", "internal", "pkg"}, func(rel string, _ *token.FileSet, file *ast.File) {
		isZeroRedisSvc := false
		for _, prefix := range zeroRedisPrefixes {
			if strings.HasPrefix(rel, prefix) {
				isZeroRedisSvc = true
				break
			}
		}

		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}

			if importPath == "github.com/redis/go-redis/v9" && !strings.HasPrefix(rel, "internal/infra/redis/") {
				t.Errorf("%s imports %q directly; use internal/infra/connroute.Router via internal/infra.ProvideRouteStore instead", rel, importPath)
			}

			if importPath == "chat_server/internal/infra/redis" &&
				rel != "internal/infra/wire_providers.go" &&
				!strings.HasPrefix(rel, "internal/infra/redis/") {
				t.Errorf("%s imports %q directly; depend on connroute.Store / connroute.Router instead", rel, importPath)
			}

			if isZeroRedisSvc && (importPath == "chat_server/internal/infra/connroute" ||
				importPath == "chat_server/internal/infra/redis" ||
				importPath == "github.com/redis/go-redis/v9") {
				t.Errorf("%s imports %q; user_service, group_service, and cdc_service must stay zero-Redis (persist state in service-owned MySQL tables instead)", rel, importPath)
			}
		}

		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if isZeroRedisSvc && sel.Sel.Name == "ProvideRouteStore" {
				t.Errorf("%s references ProvideRouteStore; user_service, group_service, and cdc_service must stay zero-Redis", rel)
			}
			if strings.HasPrefix(rel, "app/") && sel.Sel.Name == "SubmitTask" {
				t.Errorf("%s calls SubmitTask directly; use connroute.Router high-level async methods (RenewAsync / UnbindIfMatchAsync) instead", rel)
			}
			if strings.HasPrefix(rel, "internal/infra/connroute/") {
				if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "time" && sel.Sel.Name == "Sleep" {
					t.Errorf("%s calls time.Sleep inside connroute; use Router.afterFunc (time.AfterFunc) for non-blocking retry instead", rel)
				}
			}
			return true
		})
	})

	cacheKeyPath := filepath.Join(root, "pkg/constants/cache_key.go")
	fset := token.NewFileSet()
	cacheKeyFile, err := parser.ParseFile(fset, cacheKeyPath, nil, 0)
	if err != nil {
		t.Fatalf("parse cache_key.go: %v", err)
	}
	var constNames []string
	var userConnVal string
	for _, decl := range cacheKeyFile.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				constNames = append(constNames, name.Name)
				if name.Name == "CacheKeyUserConn" && i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok {
						userConnVal, _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	if len(constNames) != 1 || constNames[0] != "CacheKeyUserConn" || userConnVal != "user:conn:" {
		t.Errorf("pkg/constants/cache_key.go defines %v (CacheKeyUserConn=%q); Redis is reserved exclusively for connroute (CacheKeyUserConn = \"user:conn:\") — store tokens, seq, idempotency, and checkpoints in MySQL", constNames, userConnVal)
	}
}

func TestArch_NoDeprecatedDependenciesOrPackages(t *testing.T) {
	root := repoRoot(t)
	goModBytes, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	goMod := string(goModBytes)

	forbiddenDeps := map[string]string{
		"go.etcd.io/etcd":                     "use Kubernetes/Compose Service DNS (*_SERVICE_GRPC_ADDR) instead of etcd",
		"github.com/prometheus/client_golang": "use structured go.uber.org/zap logging instead of Prometheus metrics",
		"github.com/lesismal/nbio":            "use github.com/coder/websocket with net/http instead of nbio",
		"github.com/segmentio/kafka-go":       "use github.com/twmb/franz-go instead of segmentio/kafka-go",
	}
	for mod, replacement := range forbiddenDeps {
		if strings.Contains(goMod, mod) {
			t.Errorf("go.mod contains deprecated dependency %q; %s", mod, replacement)
		}
	}

	forbiddenDirs := map[string]string{
		"pkg/errorx":     "declare AIP-193 enum *ErrorReason in api/proto/*.proto via protoc-gen-go-errors instead",
		"pkg/idempotent": "use MySQL-backed internal/infra/idempotency instead of Redis Lua pkg/idempotent",
		"pkg/discovery":  "use Kubernetes/Compose Service DNS instead of pkg/discovery",
	}
	for rel, replacement := range forbiddenDirs {
		if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
			t.Errorf("deprecated directory %s exists; %s", rel, replacement)
		}
	}
}

func TestArch_DomainNamingNoForbiddenTerms(t *testing.T) {
	root := repoRoot(t)
	forbiddenTerms := map[string]string{
		"WsGateway":           "use UserConn / connector",
		"GatewayService":      "use ConnectorService",
		"GatewayRoute":        "use ConnRoute",
		"GatewaySession":      "use UserConn",
		"ChatServer":          "use ConnectorServer",
		"CacheKeyUserGateway": "use CacheKeyUserConn",
		"OnlineCache":         "use ConnRoute",
		"RouteCache":          "use ConnRoute",
		"RequestDedup":        "use idempotency (TokenIdempotency)",
		"DedupTable":          "use IdempotencyTable (idempotency_record)",
		"BizCode":             "use ErrorReason (Google AIP-193)",
	}

	checkName := func(location, name string) {
		for banned, replacement := range forbiddenTerms {
			if strings.Contains(strings.ToLower(name), strings.ToLower(banned)) {
				t.Errorf("%s uses forbidden legacy term %q in identifier %q; %s", location, banned, name, replacement)
			}
		}
	}

	walkNonTestGoFiles(t, root, []string{"app", "internal", "pkg"}, func(rel string, _ *token.FileSet, file *ast.File) {
		if strings.HasSuffix(rel, "_gen.go") {
			return
		}
		checkName(rel, file.Name.Name)
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.IsExported() {
					checkName(rel, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							checkName(rel, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if id.IsExported() {
								checkName(rel, id.Name)
							}
						}
					}
				}
			}
		}
	})

	protoMatches, err := filepath.Glob(filepath.Join(root, "api/proto/*.proto"))
	if err != nil {
		t.Fatalf("glob protos: %v", err)
	}
	serviceOrEnumRe := regexp.MustCompile(`(?m)^\s*(?:service|enum|message)\s+([A-Za-z0-9_]+)`)
	for _, p := range protoMatches {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		rel, _ := filepath.Rel(root, p)
		for _, m := range serviceOrEnumRe.FindAllStringSubmatch(string(raw), -1) {
			checkName(filepath.ToSlash(rel), m[1])
		}
	}
}

func TestArch_ProtoAIP193AndReservedFields(t *testing.T) {
	root := repoRoot(t)
	errorReasonProtos := []string{
		"api/proto/user.proto",
		"api/proto/friendship.proto",
		"api/proto/group.proto",
		"api/proto/message.proto",
	}
	reasonEnumRe := regexp.MustCompile(`(?m)^\s*enum\s+\w+ErrorReason\s*\{`)
	for _, rel := range errorReasonProtos {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		content := string(raw)
		if !reasonEnumRe.MatchString(content) || !strings.Contains(content, "[(errors.code) =") {
			t.Errorf("%s must declare an AIP-193 enum *ErrorReason with [(errors.code) = ...] annotations", rel)
		}
	}

	loginDesc := (&authpb.LoginRequest{}).ProtoReflect().Descriptor()
	for _, forbidden := range []protoreflect.Name{"client_token", "idempotency_key"} {
		if loginDesc.Fields().ByName(forbidden) != nil {
			t.Errorf("auth.LoginRequest must not define %q; Login is AntiIdempotency and forbids response replay", forbidden)
		}
	}

	sendMsgDesc := (&messagepb.SendMessageRequest{}).ProtoReflect().Descriptor()
	if !sendMsgDesc.ReservedRanges().Has(12) {
		t.Error("message.SendMessageRequest must keep field number 12 reserved (removed av_data)")
	}
	if !sendMsgDesc.ReservedNames().Has("av_data") {
		t.Error("message.SendMessageRequest must keep field name \"av_data\" reserved")
	}
}

func TestArch_ServiceTopologyAndK8sInvariants(t *testing.T) {
	root := repoRoot(t)

	nginxRaw, err := os.ReadFile(filepath.Join(root, "configs/nginx.conf"))
	if err != nil {
		t.Fatalf("read configs/nginx.conf: %v", err)
	}
	nginxConf := string(nginxRaw)
	for _, wantUpstream := range []string{
		"http://user-service:8002;",
		"http://friendship-service:8004;",
		"http://group-service:8005;",
		"http://message-service:8006;",
		"http://connector:8000;",
	} {
		if !strings.Contains(nginxConf, wantUpstream) {
			t.Errorf("configs/nginx.conf missing expected upstream %q", wantUpstream)
		}
	}

	connDeployRaw, err := os.ReadFile(filepath.Join(root, "deploy/k8s/microservices/connector-deployment.yaml"))
	if err != nil {
		t.Fatalf("read connector-deployment.yaml: %v", err)
	}
	connDeploy := string(connDeployRaw)
	if !strings.Contains(connDeploy, "fieldPath: status.podIP") || !strings.Contains(connDeploy, `value: "$(POD_IP):8001"`) {
		t.Error("connector-deployment.yaml must advertise $(POD_IP):8001 via Downward API so connroute routes directly to the owning WebSocket Pod")
	}

	cdcDeployRaw, err := os.ReadFile(filepath.Join(root, "deploy/k8s/microservices/cdc-service-deployment.yaml"))
	if err != nil {
		t.Fatalf("read cdc-service-deployment.yaml: %v", err)
	}
	cdcDeploy := string(cdcDeployRaw)
	if !strings.Contains(cdcDeploy, "replicas: 1") || !strings.Contains(cdcDeploy, "type: Recreate") {
		t.Error("cdc-service-deployment.yaml must remain single-active (replicas: 1 + strategy.type: Recreate) to prevent concurrent binlog/checkpoint races")
	}

	splitDBRaw, err := os.ReadFile(filepath.Join(root, "migrations/split_db.sql"))
	if err != nil {
		t.Fatalf("read migrations/split_db.sql: %v", err)
	}
	grantRe := regexp.MustCompile(`(?i)GRANT\s+[^;]+?\s+ON\s+([^\s]+)\s+TO\s+'([^']+)'`)
	allowedDBByUser := map[string]string{
		"svc_user":       "chat_user.*",
		"svc_friendship": "chat_friendship.*",
		"svc_group":      "chat_group.*",
		"svc_message":    "chat_message.*",
		"svc_cdc":        "chat_cdc.*",
	}
	seenUser := make(map[string]bool)
	for _, m := range grantRe.FindAllStringSubmatch(string(splitDBRaw), -1) {
		target, user := m[1], m[2]
		seenUser[user] = true
		if user == "svc_cdc" && target == "*.*" && strings.Contains(strings.ToUpper(m[0]), "REPLICATION SLAVE") {
			continue
		}
		if want := allowedDBByUser[user]; target != want {
			t.Errorf("migrations/split_db.sql grants %s access to %s (want only %s); enforce Database-per-Service isolation", user, target, want)
		}
	}
	for user := range allowedDBByUser {
		if !seenUser[user] {
			t.Errorf("migrations/split_db.sql missing GRANT for %s", user)
		}
	}
}

func TestArch_CQRSNoDeprecatedEvents(t *testing.T) {
	root := repoRoot(t)
	eventPath := filepath.Join(root, "pkg/event/domain_event.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, eventPath, nil, 0)
	if err != nil {
		t.Fatalf("parse domain_event.go: %v", err)
	}
	forbiddenValues := map[string]bool{
		"group_updated": true,
		"user_updated":  true,
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, v := range vs.Values {
				lit, ok := v.(*ast.BasicLit)
				if !ok {
					continue
				}
				val, _ := strconv.Unquote(lit.Value)
				if forbiddenValues[val] {
					t.Errorf("pkg/event/domain_event.go defines removed event %q; session table no longer caches group/user profiles (hydrate on read instead)", val)
				}
			}
		}
	}
}

func TestArch_ConnectorReadPumpSynchronous(t *testing.T) {
	root := repoRoot(t)
	userConnPath := filepath.Join(root, "app/connector/internal/biz/user_conn.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, userConnPath, nil, 0)
	if err != nil {
		t.Fatalf("parse user_conn.go: %v", err)
	}

	var readPump *ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "ReadPump" {
			readPump = fn
			break
		}
	}
	if readPump == nil {
		t.Fatal("ReadPump not found in app/connector/internal/biz/user_conn.go")
	}

	calledHandler := false
	ast.Inspect(readPump.Body, func(n ast.Node) bool {
		if _, isGo := n.(*ast.GoStmt); isGo {
			t.Error("UserConn.ReadPump must not spawn goroutines; handle frames synchronously in ReadPump to preserve per-connection Kafka message ordering")
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "HandleUserMessageTaskWithProducer" {
				calledHandler = true
			}
		}
		return true
	})
	if !calledHandler {
		t.Error("UserConn.ReadPump must invoke HandleUserMessageTaskWithProducer synchronously")
	}
}
