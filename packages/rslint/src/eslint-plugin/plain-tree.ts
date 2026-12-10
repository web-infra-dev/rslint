/* rslint-disable @typescript-eslint/no-unsafe-type-assertion */
/**
 * Shared plain-data tree inspection, collision-free canonical encoding, and
 * deep cloning used by both host worker-context interning and the worker
 * rule-option template cache.
 *
 * Kept strictly free of lint-pipeline imports so `dist/eslint-plugin/host.js`
 * stays lightweight.
 */

import { types as utilTypes } from 'node:util';

export function isPrimitiveDataValue(value: unknown): boolean {
  if (value === null || value === undefined) return true;
  const t = typeof value;
  return t === 'string' || t === 'number' || t === 'boolean' || t === 'bigint';
}

/**
 * Verify `obj` is an unmodified `RegExp` instance whose sole own property is
 * the writable data property `lastIndex === 0` (no `Symbol` keys, no custom
 * prototype, and no own getters/properties shadowing `RegExp.prototype` flags
 * such as `global` or `sticky`). Never invokes user getters.
 */
function isPlainZeroIndexRegExp(obj: RegExp): boolean {
  if (
    Object.getPrototypeOf(obj) !== RegExp.prototype ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return false;
  }
  const names = Object.getOwnPropertyNames(obj);
  if (names.length !== 1 || names[0] !== 'lastIndex') {
    return false;
  }
  const lastIndexDesc = Object.getOwnPropertyDescriptor(obj, 'lastIndex');
  return (
    lastIndexDesc !== undefined &&
    lastIndexDesc.get === undefined &&
    lastIndexDesc.set === undefined &&
    lastIndexDesc.writable === true &&
    lastIndexDesc.value === 0
  );
}

/**
 * Verify `value` is a DAG-free plain data tree composed only of primitives,
 * unmodified `lastIndex === 0` `RegExp`s, dense plain `Array`s, and
 * `Object.prototype` / `null`-prototype plain objects with enumerable own data
 * properties and zero `Symbol` keys or `Proxy` wrappers.
 *
 * Rejects cycles, shared intra-tree object references (`a === b`), custom class
 * instances, functions, symbols, non-enumerable properties, and accessor
 * getters/setters without ever invoking any getter.
 */
export function isPlainDataTree(
  value: unknown,
  seen: Set<object> = new Set<object>(),
): boolean {
  if (isPrimitiveDataValue(value)) return true;
  if (typeof value !== 'object' || value === null) return false;
  const obj: object = value;
  if (utilTypes.isProxy(obj)) return false;
  if (seen.has(obj)) return false;
  seen.add(obj);

  if (obj instanceof RegExp) {
    return isPlainZeroIndexRegExp(obj);
  }

  if (Array.isArray(obj)) {
    if (
      Object.getPrototypeOf(obj) !== Array.prototype ||
      Object.getOwnPropertySymbols(obj).length !== 0 ||
      Object.getOwnPropertyNames(obj).length !== obj.length + 1
    ) {
      return false;
    }
    for (let i = 0; i < obj.length; i++) {
      const desc = Object.getOwnPropertyDescriptor(obj, i);
      if (
        !desc ||
        desc.get !== undefined ||
        desc.set !== undefined ||
        !desc.enumerable ||
        !isPlainDataTree(desc.value, seen)
      ) {
        return false;
      }
    }
    return true;
  }

  const proto = Object.getPrototypeOf(obj);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return false;
  }
  const names = Object.getOwnPropertyNames(obj);
  for (let i = 0; i < names.length; i++) {
    const desc = Object.getOwnPropertyDescriptor(obj, names[i]);
    if (
      !desc ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !desc.enumerable ||
      !isPlainDataTree(desc.value, seen)
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Compute a collision-free canonical encoding for `value` iff `isPlainDataTree`
 * holds; otherwise returns `null` without invoking any user getters.
 */
export function tryCanonicalizePlainTree(
  value: unknown,
  seen: Set<object> = new Set<object>(),
): string | null {
  if (value === undefined) return 'u';
  if (value === null) return 'n';
  if (typeof value === 'boolean') return value ? 't' : 'f';
  if (typeof value === 'number') {
    if (Number.isNaN(value)) return 'd:NaN;';
    if (Object.is(value, -0)) return 'd:-0;';
    return `d:${String(value)};`;
  }
  if (typeof value === 'bigint') {
    return `b:${value.toString()};`;
  }
  if (typeof value === 'string') {
    return `s${value.length}:${value}`;
  }
  if (typeof value !== 'object') {
    return null;
  }

  const obj: object = value;
  if (utilTypes.isProxy(obj)) return null;
  if (seen.has(obj)) return null;
  seen.add(obj);

  if (obj instanceof RegExp) {
    if (!isPlainZeroIndexRegExp(obj)) {
      return null;
    }
    return `r${obj.flags.length}:${obj.flags}:${obj.source.length}:${obj.source}`;
  }

  if (Array.isArray(obj)) {
    if (
      Object.getPrototypeOf(obj) !== Array.prototype ||
      Object.getOwnPropertySymbols(obj).length !== 0 ||
      Object.getOwnPropertyNames(obj).length !== obj.length + 1
    ) {
      return null;
    }
    const parts: string[] = [`[${obj.length}:`];
    for (let i = 0; i < obj.length; i++) {
      const desc = Object.getOwnPropertyDescriptor(obj, i);
      if (
        !desc ||
        desc.get !== undefined ||
        desc.set !== undefined ||
        !desc.enumerable
      ) {
        return null;
      }
      const elem = tryCanonicalizePlainTree(desc.value, seen);
      if (elem === null) return null;
      parts.push(elem);
    }
    parts.push(']');
    return parts.join('');
  }

  const proto = Object.getPrototypeOf(obj);
  if (
    (proto !== Object.prototype && proto !== null) ||
    Object.getOwnPropertySymbols(obj).length !== 0
  ) {
    return null;
  }

  const names = Object.getOwnPropertyNames(obj);
  const parts: string[] = [`${proto === null ? 'o' : '{'}${names.length}:`];
  for (let i = 0; i < names.length; i++) {
    const k = names[i];
    const desc = Object.getOwnPropertyDescriptor(obj, k);
    if (
      !desc ||
      desc.get !== undefined ||
      desc.set !== undefined ||
      !desc.enumerable
    ) {
      return null;
    }
    const child = tryCanonicalizePlainTree(desc.value, seen);
    if (child === null) return null;
    parts.push(`s${k.length}:${k}`, child);
  }
  parts.push('}');
  return parts.join('');
}

/**
 * Deep-clone a value that already passed `isPlainDataTree` /
 * `tryCanonicalizePlainTree`. Preserves `null`-prototype objects, `RegExp`
 * source/flags (with fresh `lastIndex === 0`), and `'__proto__'` own data keys.
 */
export function clonePlainTree<T>(value: T): T {
  if (value === null || typeof value !== 'object') return value;
  if (value instanceof RegExp) {
    return new RegExp(value.source, value.flags) as unknown as T;
  }
  if (Array.isArray(value)) {
    const out = new Array<unknown>(value.length);
    for (let i = 0; i < value.length; i++) {
      out[i] = clonePlainTree(value[i]);
    }
    return out as unknown as T;
  }
  const proto = Object.getPrototypeOf(value);
  const out = (proto === null ? Object.create(null) : {}) as Record<
    string,
    unknown
  >;
  const keys = Object.keys(value);
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    const cloned = clonePlainTree((value as Record<string, unknown>)[k]);
    if (k === '__proto__') {
      Object.defineProperty(out, k, {
        value: cloned,
        writable: true,
        enumerable: true,
        configurable: true,
      });
    } else {
      out[k] = cloned;
    }
  }
  return out as unknown as T;
}
