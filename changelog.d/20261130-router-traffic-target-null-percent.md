The router-service traffic preflight honors Cloud Run's documented zero default
for omitted or null traffic percentages while requiring valid revision
identities and exactly one explicit 100% serving target. It permits safe staging
with a retained untagged zero-allocation revision; it does not change traffic or
claim a deployment.
