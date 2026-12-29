import { BrowserRslintService } from './browser.js';
import { RSLintService, Diagnostic } from '@rslint/core/service';
declare const WEB_WORKER_SOURCE_CODE: string;
async function initialize(options: { wasmURL: string }) {
  const blob = new Blob([WEB_WORKER_SOURCE_CODE], { type: 'text/javascript' });
  const workerUrl = URL.createObjectURL(blob);
  const browserService = new BrowserRslintService({
    workerUrl,
    wasmUrl: options.wasmURL,
    revokeWorkerUrl: true,
  });
  try {
    return new RSLintService(browserService);
  } catch (err) {
    browserService.terminate();
    throw err;
  }
}

export { initialize, type RSLintService, type Diagnostic };

// Export AST info types for Playground
export type {
  GetAstInfoRequest,
  GetAstInfoResponse,
  NodeInfo,
  TypeInfo,
  SymbolInfo,
  SignatureInfo,
  FlowInfo,
  ParameterInfo,
  TypeParamInfo,
  IndexInfo,
  TypePredicateInfo,
} from '@rslint/core/service';
