import type {
  TypeServiceDescriptor,
  TypeServiceProjection,
  TypeServiceQuery,
} from '../languages/js/type-service-protocol.js';

export interface TypeServiceHostRequest {
  session: string;
  generation: number;
  open?: boolean;
  projection?: string;
  queries?: readonly TypeServiceQuery[];
  source?: string;
  metadataOnly?: boolean;
}
export type TypeServiceProjectionData = Omit<
  TypeServiceProjection,
  'sourceFileName' | 'binding' | 'tree'
>;
export interface TypeServiceHostResponse {
  status?: 'closed' | 'cancelled';
  descriptor?: TypeServiceDescriptor;
  projection?: TypeServiceProjectionData & { tree: string | Uint8Array };
  packets?: readonly (string | Uint8Array)[];
  source?: {
    fileName: string;
    path?: string;
    languageVersion?: number;
    tree?: string | Uint8Array;
  };
}
export type TypeServiceHostTransport = (
  request: TypeServiceHostRequest,
  signal?: AbortSignal,
) => Promise<TypeServiceHostResponse>;

/**
 * Internal transport projection shape allowing compact binary "RTO1" origins
 * between `NodeRslintService`/CLI IPC, `PluginTypeServices`, `HostTypeBridge`,
 * and `WorkerTypeServices`. Public `TypeServiceHostResponse['projection']`
 * always exposes decoded `origins`, `reverse`, and `aliases`.
 */
export type InternalTypeServiceProjectionPayload =
  | (Omit<TypeServiceProjectionData, 'origins'> & {
      readonly origins: readonly number[] | Uint32Array;
      tree: string | Uint8Array;
    })
  | { tree: string | Uint8Array; originsBinary: Uint8Array };

export interface InternalTypeServiceHostResponse extends Omit<
  TypeServiceHostResponse,
  'projection'
> {
  projection?: InternalTypeServiceProjectionPayload;
}

export type InternalTypeServiceHostTransport = (
  request: TypeServiceHostRequest,
  signal?: AbortSignal,
) => Promise<InternalTypeServiceHostResponse>;
