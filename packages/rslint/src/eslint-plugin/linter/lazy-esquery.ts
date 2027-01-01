/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
// @ts-expect-error -- esquery has no published types
import esqueryPkg from 'esquery';

const api = esqueryPkg as unknown as {
  parse: (s: string) => object;
  matches: (
    node: object,
    selector: object,
    ancestry: readonly object[],
    options?: object,
  ) => boolean;
};

export const { parse, matches } = api;
