// Links from the UI into the documentation site. The documentation is a site
// of its own rather than anything the registry serves, so every link here
// leaves the origin.

/** docsHref is the root of the documentation site, which the shell's Docs
 * link opens. */
export const docsHref = 'https://lennylabs.github.io/podium';

/** attestationTroubleshootingHref is the troubleshooting section for an
 * attestation outcome the registry serves as failed. It lists the cause and
 * the fix of each code and constraint a served outcome carries, which is what
 * a reader of a failed Authorship section has to act on. */
export const attestationTroubleshootingHref = `${docsHref}/signing-and-attestation/troubleshooting#a-podium-artifact-show-outcome`;

/** layerAttestationTroubleshootingHref is the troubleshooting section for
 * the codes a layer's attestation record and a refused reingest carry, which
 * is what `podium layer show` and `podium layer reingest` print. The layer
 * panel's trust detail and its reingest result link their codes here. */
export const layerAttestationTroubleshootingHref = `${docsHref}/signing-and-attestation/troubleshooting#podium-layer-show-and-podium-layer-reingest`;

/** trustPolicyRefusalHref is the troubleshooting section for a layer trust
 * policy that a registration or an update is refused for, which the layer
 * dialogs' Trust section links its refusals to. */
export const trustPolicyRefusalHref = `${docsHref}/signing-and-attestation/troubleshooting#a-refused-layer-trust-policy`;
