// A test-only host: supplies a bound Program and an injected synchronous
// query endpoint. No linter entrypoint or Go rule participates in this host.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/microsoft/TypeScript/tsc/shim/api/encoder"
	"github.com/microsoft/TypeScript/tsc/shim/ast"
	"github.com/microsoft/TypeScript/tsc/shim/bundled"
	"github.com/microsoft/TypeScript/tsc/shim/core"
	"github.com/microsoft/TypeScript/tsc/shim/tspath"
	"github.com/microsoft/TypeScript/tsc/shim/vfs/osvfs"
	"github.com/web-infra-dev/rslint/internal/languages/js/estree"
	"github.com/web-infra-dev/rslint/internal/program"
	"github.com/web-infra-dev/rslint/internal/typeservice"
	"github.com/web-infra-dev/rslint/internal/utils/hostfs"
	"github.com/web-infra-dev/rslint/internal/utils/scopeanalysis"
)

type request struct {
	MetadataOnly bool              `json:"metadataOnly"`
	SyntaxOnly   bool              `json:"syntaxOnly"`
	Method       string            `json:"method"`
	Config       string            `json:"config"`
	File         string            `json:"file"`
	Query        typeservice.Query `json:"query"`
	Generation   uint32            `json:"generation"`
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 32<<20)
	output := json.NewEncoder(os.Stdout)
	var session *typeservice.Session
	var syntaxOnly bool
	var p *program.Program
	var projector estree.Builder
	defer func() {
		if session != nil {
			session.Close()
		}
	}()
	for scanner.Scan() {
		func() {
			var req request
			var value any
			var err error
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("%v", recovered)
				}
				response := map[string]any{"result": value}
				if err != nil {
					response = map[string]any{"error": err.Error()}
				}
				if err := output.Encode(response); err != nil {
					panic(err)
				}
			}()
			if err = json.Unmarshal(scanner.Bytes(), &req); err != nil {
				return
			}
			switch req.Method {
			case "init":
				if session != nil {
					session.Close()
				}
				cwd, readErr := os.Getwd()
				if readErr != nil {
					err = readErr
					return
				}
				cwd = tspath.NormalizePath(cwd)
				fs := bundled.WrapFS(osvfs.FS())
				host := hostfs.CreateCompilerHost(cwd, fs)
				raw, buildErr := hostfs.CreateProgram(false, fs, cwd, req.Config, host)
				if buildErr != nil {
					err = buildErr
					return
				}
				p = program.NewFromCompiler(raw)
				eligible := []*ast.SourceFile{}
				for _, name := range p.RootFileNames() {
					if f := p.GetSourceFile(name); f != nil {
						eligible = append(eligible, f)
					}
				}
				syntaxOnly = req.SyntaxOnly
				if syntaxOnly {
					session, err = typeservice.NewSyntaxOnly(context.Background(), p, eligible)
				} else {
					session, err = typeservice.New(context.Background(), p, eligible)
				}
				if err == nil {
					value, err = session.Descriptor()
				}
			case "project":
				if session == nil {
					err = errors.New("session not initialized")
					return
				}
				f := p.GetSourceFile(tspath.NormalizePath(req.File))
				if f == nil {
					err = errors.New("missing source")
					return
				}
				binding, bindErr := session.BindTarget(f)
				if bindErr != nil {
					err = bindErr
					return
				}
				ctx := context.Background()
				options := estree.Options{
					SourceType: "module",
					HasBOM:     strings.HasPrefix(f.Text(), "\ufeff"),
					TSESTree:   !syntaxOnly,
				}
				tree, table, encodeErr := encoder.EncodeSourceFile(f)
				if encodeErr != nil {
					err = encodeErr
					return
				}
				frame, origins, projectErr := projector.BuildWithOrigins(ctx, f, options, table)
				projector.Reset()
				scope := scopeanalysis.ResolvePluginScope(p.Options(), f, !syntaxOnly)
				value = struct {
					estree.OriginTables
					Frame          []byte                     `json:"frame"`
					Tree           []byte                     `json:"tree"`
					SourceFileName string                     `json:"sourceFileName"`
					Binding        typeservice.Binding        `json:"binding"`
					Scope          *scopeanalysis.PluginScope `json:"scope,omitzero"`
				}{origins, frame, tree, f.FileName().AsString(), binding, scope}
				err = projectErr
			case "source":
				if session == nil {
					err = errors.New("session not initialized")
					return
				}
				f, sourceErr := session.Source(req.Generation, tspath.NormalizePath(req.File))
				if sourceErr != nil {
					err = sourceErr
					return
				}
				if f != nil {
					langVer := typeservice.SourceLanguageVersion(f)
					if req.MetadataOnly {
						value = struct {
							FileName        string            `json:"fileName"`
							Path            string            `json:"path"`
							LanguageVersion core.ScriptTarget `json:"languageVersion,omitempty,omitzero"`
						}{f.FileName().AsString(), string(f.PathKey()), langVer}
						return
					}
					tree, _, encodeErr := encoder.EncodeSourceFile(f)
					err = encodeErr
					value = struct {
						FileName        string            `json:"fileName"`
						Path            string            `json:"path"`
						LanguageVersion core.ScriptTarget `json:"languageVersion,omitempty,omitzero"`
						Tree            []byte            `json:"tree"`
					}{f.FileName().AsString(), string(f.PathKey()), langVer, tree}
				}
			case "query":
				if session == nil {
					err = errors.New("session not initialized")
					return
				}
				value, err = session.Query(context.Background(), req.Query)
			case "close":
				if session != nil {
					session.Close()
				}
				value = true
			default:
				err = errors.New("unsupported harness request")
			}
		}()
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
