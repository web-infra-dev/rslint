/** Canonical child order and the independent frame-schema contract. */
import { readFileSync } from 'node:fs';

import { describe, test, expect } from 'rstack/test';
import { KEYS as eslintCoreKeys } from 'eslint-visitor-keys';

import {
  VISITOR_KEYS,
  getVisitorKeys,
} from '../../../src/languages/js/visitor-keys.js';
import {
  FRAME_FALLBACK_CHILD_KEYS,
  FRAME_SCHEMAS,
} from '../../../src/languages/js/frame-schema.js';

// Go's schema child keys; TestSchemaVisitorKeysMatchNodeContract keeps this
// file in sync with internal/languages/js/estree.
const frameVisitorKeys = JSON.parse(
  readFileSync(
    new URL(
      '../../../../../internal/languages/js/estree/testdata/frame_visitor_keys.json',
      import.meta.url,
    ),
    'utf8',
  ),
) as {
  fallbackTypes: string[];
  visitorKeys: Record<string, string[]>;
};

describe('canonical visitor keys', () => {
  test('Go frame child keys follow typescript-eslint', () => {
    const { fallbackTypes, visitorKeys } = frameVisitorKeys;
    expect(fallbackTypes).toEqual(
      Object.keys(FRAME_FALLBACK_CHILD_KEYS).sort(),
    );
    for (const [type, keys] of Object.entries(visitorKeys)) {
      if (fallbackTypes.includes(type)) {
        // Upstream builds these with deeplyCopy; ESLint's getKeys fallback
        // reaches exactly the schema fields that hold child nodes.
        expect(
          VISITOR_KEYS[type],
          `${type} now has upstream visitor keys; drop the fallback`,
        ).toBeUndefined();
        expect(FRAME_FALLBACK_CHILD_KEYS[type], type).toEqual(keys);
      } else {
        expect(VISITOR_KEYS[type], type).toEqual(keys);
      }
    }
  });

  test('every frame type has all canonical child fields', () => {
    for (const [type, fields] of FRAME_SCHEMAS) {
      // Types that upstream builds with deeplyCopy have no canonical keys;
      // decoding uses the frame fallback while rules keep ESLint's getKeys.
      const keys = VISITOR_KEYS[type] ?? FRAME_FALLBACK_CHILD_KEYS[type];
      expect(keys, type).toBeDefined();
      for (const key of keys) expect(fields, `${type}.${key}`).toContain(key);
    }
    for (const type of Object.keys(FRAME_FALLBACK_CHILD_KEYS)) {
      expect(VISITOR_KEYS[type], type).toBeUndefined();
      expect(
        FRAME_SCHEMAS.some(([name]) => name === type),
        type,
      ).toBe(true);
    }
  });

  test('JavaScript child order follows ESLint', () => {
    for (const [type, coreKeys] of Object.entries(eslintCoreKeys)) {
      expect(
        VISITOR_KEYS[type]?.filter((key) => coreKeys.includes(key)),
        type,
      ).toEqual(coreKeys);
    }
  });

  test('known types use canonical keys independently of the frame node set', () => {
    expect(
      getVisitorKeys({
        type: 'JSXElement',
        openingElement: {},
        children: [],
        closingElement: {},
        extra: {},
        parent: {},
      }),
    ).toEqual(['openingElement', 'children', 'closingElement']);
    expect(getVisitorKeys({ type: 'TSAbstractKeyword', child: {} })).toEqual(
      [],
    );
  });

  test('unknown synthetic nodes follow ESLint metadata exclusions', () => {
    expect(
      getVisitorKeys({
        type: 'WrapperSynthetic',
        child: {},
        parent: {},
        leadingComments: [],
        trailingComments: [],
        _metadata: {},
      }),
    ).toEqual(['type', 'child']);
  });
});
