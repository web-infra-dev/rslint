import type {
  InternalTypeServiceHostResponse,
  InternalTypeServiceHostTransport,
  TypeServiceHostRequest,
} from './plugin-type-service-protocol.js';

const compactPluginWireServices = new WeakSet<object>();
const backendNativeTypeQueriers = new WeakMap<
  object,
  InternalTypeServiceHostTransport
>();
const serviceNativeTypeQueriers = new WeakMap<
  object,
  InternalTypeServiceHostTransport
>();

/**
 * Mark an internal `RSLintService` instance (used by `Rslint` with
 * `PluginLintHost`) as capable of consuming compact `languageOptionsTable` /
 * `settingsTable` batches and binary `originsAttachment` type projections.
 *
 * Intentionally kept out of public package barrels so direct `RSLintService`
 * consumers retain the legacy `reversePluginLint`-only wire contract.
 */
export function enableCompactPluginWire(service: object): void {
  compactPluginWireServices.add(service);
}

export function hasCompactPluginWire(service: object): boolean {
  return compactPluginWireServices.has(service);
}

export function registerBackendNativeTypeQuerier(
  backend: object,
  querier: InternalTypeServiceHostTransport,
): void {
  backendNativeTypeQueriers.set(backend, querier);
}

export function getBackendNativeTypeQuerier(
  backend: object,
): InternalTypeServiceHostTransport | undefined {
  return backendNativeTypeQueriers.get(backend);
}

export function registerServiceNativeTypeQuerier(
  service: object,
  querier: InternalTypeServiceHostTransport,
): void {
  serviceNativeTypeQueriers.set(service, querier);
}

export async function queryServiceNativePluginTypes(
  service: object,
  request: TypeServiceHostRequest,
): Promise<InternalTypeServiceHostResponse> {
  const querier = serviceNativeTypeQueriers.get(service);
  if (!querier) {
    throw new Error('rslint service has no native plugin type querier');
  }
  return querier(request);
}
