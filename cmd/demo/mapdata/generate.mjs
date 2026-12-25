/**
 * Converts the pinned U.S. Atlas TopoJSON to SVG paths and projects the DataHub
 * ZCTA internal points. Takes the Atlas JSON and ZCTA CSV filenames, in that
 * order, and writes the projected map data to stdout.
 */
import { readFileSync } from "node:fs";
import { csvParse } from "d3-dsv";
import { geoAlbersUsa, geoPath } from "d3-geo";
import { feature } from "topojson-client";

// State FIPS codes used by the Census geometry and the corresponding postal codes.
const codes = `
01 AL 02 AK 04 AZ 05 AR 06 CA 08 CO 09 CT 10 DE 11 DC 12 FL 13 GA 15 HI
16 ID 17 IL 18 IN 19 IA 20 KS 21 KY 22 LA 23 ME 24 MD 25 MA 26 MI 27 MN
28 MS 29 MO 30 MT 31 NE 32 NV 33 NH 34 NJ 35 NM 36 NY 37 NC 38 ND 39 OH
40 OK 41 OR 42 PA 44 RI 45 SC 46 SD 47 TN 48 TX 49 UT 50 VT 51 VA 53 WA
54 WV 55 WI 56 WY`;
const postalCodes = new Map(Array.from(codes.matchAll(/(\d{2}) ([A-Z]{2})/g), ([, fips, code]) => [fips, code]));

const atlas = JSON.parse(readFileSync(process.argv[2], "utf8"));
const width = 975;
const height = 610;
// D3's composite Albers projection aligns the state paths and points,
// including Alaska and Hawaii insets.
const project = geoAlbersUsa().scale(1300).translate([width / 2, height / 2]);
const path = geoPath(project).digits(1);

/** Rounds SVG coordinates to the precision of the generated paths. */
const round = (value) => Number(value.toFixed(1));

// Split the records onto separate lines to make asset diffs readable.
const states = feature(atlas, atlas.objects.states).features
  .filter((state) => postalCodes.has(state.id))
  .map((state) => JSON.stringify({
    code: postalCodes.get(state.id),
    name: state.properties.name,
    path: path(state),
    bounds: path.bounds(state).flat().map(round),
  }));
const supportedStates = new Set(postalCodes.values());
// Parse CSV with quoting support and leave ZIP values as strings to retain leading zeros.
const zctas = csvParse(readFileSync(process.argv[3], "utf8"));
const zips = [];
for (const { zcta, state, longitude, latitude } of zctas) {
  // Outside the map's supported states there are no outlines or state drill-downs.
  if (!supportedStates.has(state)) continue;
  const point = project([Number(longitude), Number(latitude)]);
  if (point === null) continue;
  const [x, y] = point.map(round);
  zips.push(`${JSON.stringify(zcta)}:${JSON.stringify({ state, x, y })}`);
}

console.log(`{"width":${width},"height":${height},"states":[\n${states.join(",\n")}\n],"zips":{\n${zips.join(",\n")}\n}}`);
