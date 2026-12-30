// Same online sources and zoom limits as uav_defender_web/src/components/LMap.vue.
// The board's existing Nginx tile routes listen on 8081.
export const sources = {
  gaodeSatellite: {
    name: "高德卫星图", gaode: true, maxZoom: 19, maxNativeZoom: 18,
    client: "https://webst0{s}.is.autonavi.com/appmaptile?style=6&x={x}&y={y}&z={z}",
    device: "/amap-satellite-tile?style=6&x={x}&y={y}&z={z}",
  },
  gaodeMap: {
    name: "高德道路图", gaode: true, maxZoom: 19, maxNativeZoom: 18,
    client: "https://webrd0{s}.is.autonavi.com/appmaptile?style=7&x={x}&y={y}&z={z}&lang=zh_cn&size=1&scale=1",
    device: "/amap-road-tile?style=7&x={x}&y={y}&z={z}&lang=zh_cn&size=1&scale=1",
  },
  googleSatellite: {
    name: "Google 卫星图", maxZoom: 21,
    client: "https://mt1.google.com/vt/lyrs=s&x={x}&y={y}&z={z}",
    device: "/google-tile?lyrs=s&x={x}&y={y}&z={z}",
  },
  googleMap: {
    name: "Google 道路图", maxZoom: 22,
    client: "https://mt1.google.com/vt/lyrs=m&x={x}&y={y}&z={z}",
    device: "/google-tile?lyrs=m&x={x}&y={y}&z={z}",
  },
};

// Adapted from src/utils/leaflet/CoordConverter.js in the reference project.
// Convert the marker once for Gaode. The receiver and displayed numbers stay WGS-84.
export function mapPoint({ latitude: lat, longitude: lng }, source) {
  if (!source.gaode || lng < 72.004 || lng > 137.8347 || lat < 0.8293 || lat > 55.8271) return [lat, lng];
  const { PI, sin, cos, sqrt, abs } = Math;
  const x = lng - 105, y = lat - 35;
  const a = 6378245, ee = 0.006693421622965943;
  const rad = lat * PI / 180;
  const magic = 1 - ee * sin(rad) ** 2;
  const wave = (20 * sin(6 * x * PI) + 20 * sin(2 * x * PI)) * 2 / 3;
  const dLat = -100 + 2*x + 3*y + 0.2*y*y + 0.1*x*y + 0.2*sqrt(abs(x)) + wave
    + (20*sin(y*PI) + 40*sin(y*PI/3) + 160*sin(y*PI/12) + 320*sin(y*PI/30)) * 2/3;
  const dLng = 300 + x + 2*y + 0.1*x*x + 0.1*x*y + 0.1*sqrt(abs(x)) + wave
    + (20*sin(x*PI) + 40*sin(x*PI/3) + 150*sin(x*PI/12) + 300*sin(x*PI/30)) * 2/3;
  return [lat + dLat*180*magic*sqrt(magic)/(a*(1-ee)*PI), lng + dLng*180*sqrt(magic)/(a*cos(rad)*PI)];
}
