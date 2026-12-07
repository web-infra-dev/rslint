import { resolveRslintBinary } from '../internal/resolve-binary.js';

export type RunCLIOptions = {
  /**
   * The command-line arguments to parse, matching the shape of Node.js `process.argv`
   * @default process.argv
   */
  argv?: string[];
};

export async function run(
  binPath: string,
  argv: string[],
  startTime: number,
): Promise<number> {
  // Capture invocation cwd synchronously before the dynamic import so a caller
  // calling `process.chdir()` before awaiting `runCLI()` targets the original
  // directory.
  const cwd = process.cwd();
  const { runEngine } = await import('./engine.js');
  return runEngine({
    binPath,
    goArgs: ['--cli', ...argv],
    cwd,
    runtime: { startTimeMs: startTime },
  });
}

export async function runCLI({
  argv = process.argv,
}: RunCLIOptions = {}): Promise<void> {
  const startTime = Date.now();
  const exitCode = await run(resolveRslintBinary(), argv.slice(2), startTime);
  // Let stdout/stderr flush naturally instead of terminating the process.
  process.exitCode = exitCode;
}
