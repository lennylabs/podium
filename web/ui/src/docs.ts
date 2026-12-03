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

/** tenantFloorPage is the documentation page of the tenant trust floor. */
const tenantFloorPage = `${docsHref}/signing-and-attestation/registry/tenant-floor`;

/** tenantFloorHref is the section of the tenant trust floor page that states
 * how the floor is set on a single-tenant and on a multi-tenant registry. The
 * Trust page links there for a floor whose source it does not know. */
export const tenantFloorHref = `${tenantFloorPage}#set-the-floor`;

/** deploymentFloorHref is the part of that section for a single-tenant
 * registry, whose floor the read reports with the source `deployment`: the
 * setting the registry process reads at its start. */
export const deploymentFloorHref = `${tenantFloorPage}#on-a-single-tenant-registry`;

/** tenantObjectFloorHref is the part of that section for a multi-tenant
 * registry, whose floor the read reports with the source `tenant`: the
 * members of the tenant object the instance operator sets. */
export const tenantObjectFloorHref = `${tenantFloorPage}#on-a-multi-tenant-registry`;

/** requirementsFileHref is the section of the layer trust policy page that
 * states the format of a requirements file, which the layer dialogs' Trust
 * section links beside its requirements field. */
export const requirementsFileHref = `${docsHref}/signing-and-attestation/registry/trust-policy#requirements-file`;

/** errorCodesHref is the error code reference. The trust floor page links
 * the code of a refused read there, because a refused admin read is no
 * attestation failure and the troubleshooting page has no row for it. */
export const errorCodesHref = `${docsHref}/reference/error-codes`;
