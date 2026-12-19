// cspell:ignore vecmap symtab typetab primtypes
use serde::{Deserialize, Deserializer};
use serde_bytes::Bytes;
#[derive(Debug, Clone, Deserialize)]
#[non_exhaustive]
pub struct ProjectResponse<'base> {
    #[serde(borrow)]
    pub root_files: Vec<&'base str>,
    pub source_files: Vec<&'base Bytes>,
    pub module_list: Vec<&'base str>,
    #[serde(default)]
    pub module_exports: Vec<Vec<u32>>,
    pub semantic: Semantic,
    pub diagnostics: Vec<Diagnostic>,
    pub source_file_extra: Vec<SourceFileExtra>,
}
#[derive(Debug, Clone, Deserialize)]
pub struct SourceFileExtra {
    pub has_common_js_module_indicator: bool,
    pub has_external_module_indicator: bool,
}
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
pub struct Location {
    pub start: u32,
    pub end: u32,
}
#[derive(Debug, Clone, Deserialize)]
pub struct Diagnostic {
    pub message: String,
    pub category: u32,
    #[serde(default)]
    pub file: Option<u32>,
    #[serde(default)]
    pub loc: Option<Location>,
}
#[derive(Debug, Clone, Deserialize)]
pub struct Semantic {
    #[serde(deserialize_with = "vecmap")]
    pub symtab: Vec<(u32, SymbolData)>,
    #[serde(deserialize_with = "vecmap")]
    pub typetab: Vec<(u32, TypeData)>,
    #[serde(deserialize_with = "vecmap")]
    pub sym2type: Vec<(u32, u32)>,
    #[serde(deserialize_with = "vecmap")]
    pub node2sym: Vec<(NodeReference, u32)>,
    // Import specifiers without module symbols (source node -> resolved module ID).
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub node2module: Vec<(NodeReference, u32)>,
    #[serde(deserialize_with = "vecmap")]
    pub node2type: Vec<(NodeReference, u32)>,
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub node_flags: Vec<(NodeReference, u32)>,
    pub primtypes: PrimTypes,
    // (aliasSymbolId, targetSymbolId)
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub alias_symbols: Vec<(u32, u32)>,
    // Instantiated symbols point to original declarations; their concrete types remain separate.
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub symbol_targets: Vec<(u32, u32)>,
    // Shorthand property assignment value symbols (node -> value_symbol_id)
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub shorthand_symbols: Vec<(NodeReference, u32)>,
    // Shorthand object binding symbols (local_symbol_id -> property_symbol_id).
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub shorthand_binding_symbols: Vec<(u32, u32)>,
    // Parameter property declarations create another symbol at the same name node; node2sym keeps the primary symbol.
    #[serde(default, deserialize_with = "vecmap_or_empty")]
    pub parameter_property_symbols: Vec<(NodeReference, u32)>,
    // Shallow global names and qualified standard library and dependency declarations, including non-exports.
    // Dependency namespaces use package names, without import subpath suffixes.
    // Symbol IDs may repeat through aliases or re-exports.
    #[serde(default)]
    pub external_symbols: Vec<ExternalSymbol>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct NodeReference {
    pub sourcefile_id: u32,
    pub start: u32,
    pub end: u32,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SymbolData {
    #[serde(with = "serde_bytes")]
    pub name: Vec<u8>,
    pub flags: u32,
    pub check_flags: u32,
    #[serde(default)]
    pub decl: Option<NodeReference>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct ExternalSymbol {
    pub symbol_id: u32,
    #[serde(with = "serde_bytes")]
    pub namespace: Vec<u8>,
    #[serde(with = "serde_bytes")]
    pub name: Vec<u8>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct TypeData {
    pub id: u32,
    pub flags: u32,
    #[serde(default)]
    pub object_flags: u32,
    #[serde(default)]
    pub symbol: Option<u32>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct PrimTypes {
    pub string: u32,
    pub number: u32,
    pub any: u32,
    pub error: u32,
    pub unknown: u32,
    pub never: u32,
    pub undefined: u32,
    pub null: u32,
    pub void: u32,
    pub bool: u32,
}

fn vecmap<'de, K, V, D>(deserializer: D) -> Result<Vec<(K, V)>, D::Error>
where
    D: Deserializer<'de>,
    K: Deserialize<'de>,
    V: Deserialize<'de>,
{
    use serde::de::Visitor;
    use std::marker::PhantomData;

    struct VecMap<K, V>(PhantomData<(K, V)>);

    impl<'de, K, V> Visitor<'de> for VecMap<K, V>
    where
        K: Deserialize<'de>,
        V: Deserialize<'de>,
    {
        type Value = Vec<(K, V)>;

        fn expecting(&self, formatter: &mut std::fmt::Formatter) -> std::fmt::Result {
            write!(formatter, "vec map")
        }

        fn visit_unit<E>(self) -> Result<Self::Value, E>
        where
            E: serde::de::Error,
        {
            Ok(Vec::new())
        }

        fn visit_map<A>(self, mut map: A) -> Result<Self::Value, A::Error>
        where
            A: serde::de::MapAccess<'de>,
        {
            let len = map.size_hint().unwrap_or_default();
            let len = std::cmp::min(len, 4096);
            let mut out = Vec::with_capacity(len);

            while let Some(e) = map.next_entry()? {
                out.push(e);
            }

            Ok(out)
        }
    }

    deserializer.deserialize_map(VecMap(PhantomData))
}

fn vecmap_or_empty<'de, K, V, D>(deserializer: D) -> Result<Vec<(K, V)>, D::Error>
where
    D: Deserializer<'de>,
    K: Deserialize<'de>,
    V: Deserialize<'de>,
{
    use serde::de::Visitor;
    use std::marker::PhantomData;

    struct VecMapOrEmpty<K, V>(PhantomData<(K, V)>);

    impl<'de, K, V> Visitor<'de> for VecMapOrEmpty<K, V>
    where
        K: Deserialize<'de>,
        V: Deserialize<'de>,
    {
        type Value = Vec<(K, V)>;

        fn expecting(&self, formatter: &mut std::fmt::Formatter) -> std::fmt::Result {
            write!(formatter, "vec map or nothing")
        }

        fn visit_unit<E>(self) -> Result<Self::Value, E>
        where
            E: serde::de::Error,
        {
            Ok(Vec::new())
        }

        fn visit_none<E>(self) -> Result<Self::Value, E>
        where
            E: serde::de::Error,
        {
            Ok(Vec::new())
        }

        fn visit_map<A>(self, mut map: A) -> Result<Self::Value, A::Error>
        where
            A: serde::de::MapAccess<'de>,
        {
            let len = map.size_hint().unwrap_or_default();
            let len = std::cmp::min(len, 4096);
            let mut out = Vec::with_capacity(len);

            while let Some(e) = map.next_entry()? {
                out.push(e);
            }

            Ok(out)
        }
    }

    deserializer.deserialize_any(VecMapOrEmpty(PhantomData))
}

impl Semantic {
    /// Returns the value (local variable) symbol of an identifier in the shorthand property assignment.
    ///
    /// This is necessary as an identifier in shorthand property assignment contains two meanings:
    /// property name and property value. For example, in `{ x }`, `x` is both the property name
    /// and references the variable value.
    ///
    /// # Arguments
    /// * `location` - The node reference to query
    ///
    /// # Returns
    /// * `Some(u32)` - The symbol ID if found and has Value or Alias flags
    /// * `None` - If no symbol is found or the symbol doesn't have the required flags
    ///
    /// # Reference
    /// TypeScript implementation: https://github.com/microsoft/TypeScript/blob/9e8eaa1746b0d09c3cd29048126ef9cf24f29c03/src/compiler/checker.ts
    pub fn get_shorthand_assignment_value_symbol(&self, location: &NodeReference) -> Option<u32> {
        // Look up in the shorthand_symbols mapping
        self.shorthand_symbols
            .iter()
            .find(|(node_ref, _)| {
                node_ref.sourcefile_id == location.sourcefile_id
                    && node_ref.start == location.start
                    && node_ref.end == location.end
            })
            .map(|(_, sym_id)| *sym_id)
    }

    /// Returns the source property symbol of a shorthand object binding name.
    ///
    /// In `const { x } = value`, this maps the newly declared local `x` symbol
    /// to the property symbol equivalent to `x` in `value.x`.
    pub fn get_shorthand_binding_property_symbol(&self, local_symbol: u32) -> Option<u32> {
        self.shorthand_binding_symbols
            .iter()
            .find(|(symbol, _)| *symbol == local_symbol)
            .map(|(_, sym_id)| *sym_id)
    }

    /// Returns the extra symbol declared by a parameter property name.
    ///
    /// TypeScript parameter properties such as `constructor(private x: string)` declare two
    /// symbols at the same source location. The primary symbol remains in `node2sym`; this
    /// method returns the other one.
    pub fn get_parameter_property_symbol(&self, location: &NodeReference) -> Option<u32> {
        self.parameter_property_symbols
            .iter()
            .find(|(node_ref, _)| {
                node_ref.sourcefile_id == location.sourcefile_id
                    && node_ref.start == location.start
                    && node_ref.end == location.end
            })
            .map(|(_, sym_id)| *sym_id)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde::Serialize;

    #[test]
    fn diagnostic_deserializes_optional_file_and_location_from_cbor() {
        #[derive(Serialize)]
        struct FullWire {
            message: &'static str,
            category: u32,
            file: Option<u32>,
            loc: Option<LocationWire>,
        }

        #[derive(Serialize)]
        struct LocationWire {
            start: u32,
            end: u32,
        }

        #[derive(Serialize)]
        struct OmittedWire {
            message: &'static str,
            category: u32,
        }

        let decode = |bytes: Vec<u8>| -> Diagnostic {
            cbor4ii::serde::from_slice(&bytes).expect("CBOR diagnostic decode failed")
        };

        let null_diag = decode(
            cbor4ii::serde::to_vec(
                Vec::new(),
                &FullWire {
                    message: "fileless",
                    category: 1,
                    file: None,
                    loc: None,
                },
            )
            .unwrap(),
        );
        assert_eq!(null_diag.file, None);
        assert_eq!(null_diag.loc, None);

        let omitted_diag = decode(
            cbor4ii::serde::to_vec(
                Vec::new(),
                &OmittedWire {
                    message: "omitted",
                    category: 1,
                },
            )
            .unwrap(),
        );
        assert_eq!(omitted_diag.file, None);
        assert_eq!(omitted_diag.loc, None);

        let file_only_diag = decode(
            cbor4ii::serde::to_vec(
                Vec::new(),
                &FullWire {
                    message: "file-only",
                    category: 1,
                    file: Some(0),
                    loc: None,
                },
            )
            .unwrap(),
        );
        assert_eq!(file_only_diag.file, Some(0));
        assert_eq!(file_only_diag.loc, None);

        let zero_loc_diag = decode(
            cbor4ii::serde::to_vec(
                Vec::new(),
                &FullWire {
                    message: "zero-loc",
                    category: 1,
                    file: Some(0),
                    loc: Some(LocationWire { start: 0, end: 0 }),
                },
            )
            .unwrap(),
        );
        assert_eq!(zero_loc_diag.file, Some(0));
        assert_eq!(zero_loc_diag.loc, Some(Location { start: 0, end: 0 }));
    }
}
